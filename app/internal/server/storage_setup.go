package server

// はじめての起動の「業務データの保存場所」。
//
// 保存場所を決めるまではデータベースを開けないため、いつもの画面の口（Server）の代わりに、この最小の口だけを動かす。
//   - この端末（接続元が 127.0.0.1・::1、名前が localhost・127.0.0.1・[::1]）からだけ受け付ける
//     （名前も確かめるのは、外のサイトが名前を付け替えて〔DNS の付け替え〕この口を操作できないようにするため）
//   - 状態を変える要求は、いつもどおり Origin と CSRF のトークンを確かめる
//   - 決めたら Chosen へ知らせる。呼び出し側（cmd/gyomu）がこの口を止め、選んだ場所でいつもの起動を続ける
//
// はじめ方は 2 つ: 新しく使い始める・バックアップから復旧する。
// フォルダは、この端末の画面に Windows のフォルダを選ぶ窓を出して選べる。

import (
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/erase"
	"gyomu/app/internal/folderpick"
	"gyomu/app/internal/httpx"
)

// StorageSetupOptions は、はじめての起動で保存場所を決める口の依存。
type StorageSetupOptions struct {
	Store datalocation.Store
	// System はドライブ・フォルダを調べる機能（nil ならこの PC。試験で差し替える）
	System datalocation.System
	// Volumes はドライブの一覧（nil ならこの PC のもの）
	Volumes []string
	Brand   branding.Branding
	Version string
	// DefaultRoot は勧める保存場所（%ProgramData%\<会社>\<製品>\data）
	DefaultRoot string
	// Suffix は、ほかの内蔵ドライブの候補に使う、ドライブの下の部分（<会社>\<製品>\data）
	Suffix string
	// ProgramDir はプログラムの場所（画面に出すだけ）
	ProgramDir string
	// RestoreFileCheck は、「バックアップから始める」で戻すファイル（添付ファイル・共有資料）を確かめる口（nil なら何もしない）
	RestoreFileCheck backup.FileCheck
	// FolderPicker は、この端末（親機）の画面に Windows のフォルダを選ぶ窓を出す口（nil なら出さない。試験では差し替える）。
	// FolderPickerAvailable は、この起動で窓を出せるかの確かめ（nil なら出せるとみなす）。
	FolderPicker          folderpick.Picker
	FolderPickerAvailable func() (bool, string)
}

// StorageChoice は、決まった保存場所。
type StorageChoice struct {
	Location datalocation.Location
	// Reconnected は、入れ直す前の業務データを引き継いだこと
	Reconnected bool
	// Restored は、バックアップから始めたこと（決めた場所の作業領域に展開してあり、いつもの起動が DB を開く前に置く）
	Restored bool
}

// StorageSetup は、はじめての起動で保存場所を決めてもらう口。
type StorageSetup struct {
	opt    StorageSetupOptions
	chosen chan StorageChoice
	mu     sync.Mutex
	done   bool
}

// NewStorageSetup は口を作る。
func NewStorageSetup(opt StorageSetupOptions) *StorageSetup {
	if opt.System == nil {
		opt.System = datalocation.DefaultSystem()
	}
	if opt.Volumes == nil {
		opt.Volumes = datalocation.Volumes()
	}
	return &StorageSetup{opt: opt, chosen: make(chan StorageChoice, 1)}
}

// Chosen は、保存場所が決まったら 1 回だけ届く。
func (s *StorageSetup) Chosen() <-chan StorageChoice { return s.chosen }

// Handler は、防御の見出し・この端末だけ・CSRF を被せた口を返す。
func (s *StorageSetup) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/bootstrap", s.handleBootstrap)
	mux.HandleFunc("GET /api/storage/initial", s.handleInitial)
	mux.HandleFunc("POST /api/storage/check", errorsToJSON(s.handleCheck))
	mux.HandleFunc("POST /api/storage/initial", errorsToJSON(s.handleChoose))
	// バックアップから始める（別の PC で作ったバックアップ・外付けの媒体から）
	mux.HandleFunc("POST /api/storage/restore/list", errorsToJSON(s.handleRestoreList))
	mux.HandleFunc("POST /api/storage/restore/inspect", errorsToJSON(s.handleRestoreInspect))
	mux.HandleFunc("POST /api/storage/restore", errorsToJSON(s.handleRestoreStart))
	// この端末の画面に、Windows のフォルダを選ぶ窓を出す（業務データの場所・バックアップを保管したフォルダ）
	mux.HandleFunc("POST /api/storage/pick-folder", errorsToJSON(s.handlePickFolder))
	// 会社のデータの全消去の結果を確かめ終えた
	mux.HandleFunc("POST /api/storage/erase-result/dismiss", errorsToJSON(s.handleDismissEraseResult))
	// ほかの API は「保存場所がまだ決まっていない」と答える（画面は bootstrap の storage_required で案内する）
	notReady := func(w http.ResponseWriter, r *http.Request) { httpx.WriteError(w, r, storageRequired()) }
	mux.HandleFunc("GET /api/", notReady)
	mux.HandleFunc("POST /api/", notReady)
	mux.Handle("GET /", (&Server{}).staticHandler())
	return httpx.Chain(mux,
		httpx.Recover,
		httpx.RequestID,
		httpx.SecurityHeaders,
		localOnly,
		httpx.AccessLog,
		httpx.CSRF,
	)
}

func errorsToJSON(h handlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			httpx.WriteError(w, r, translateError(err))
		}
	}
}

func storageRequired() *httpx.APIError {
	return &httpx.APIError{
		Status:  http.StatusServiceUnavailable,
		Code:    "storage_required",
		Message: "業務データの保存場所がまだ決まっていません。",
		Remedy:  "この端末のブラウザで、はじめの設定の「業務データの保存場所」を決めてください。",
	}
}

// localOnly は、この端末からの接続（接続元と名前の両方）だけを通す。
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fromLocal, localName := loopbackRequest(r)
		if !fromLocal {
			httpx.WriteError(w, r, &httpx.APIError{
				Status: http.StatusForbidden, Code: "local_only",
				Message: "業務データの保存場所は、アプリを入れたパソコン（親機）からだけ決められます。",
				Remedy:  "親機のブラウザで http://localhost を開いてください。",
			})
			return
		}
		if !localName {
			httpx.WriteError(w, r, &httpx.APIError{
				Status: http.StatusForbidden, Code: "local_only",
				Message: "この名前では開けません。",
				Remedy:  "親機のブラウザで http://localhost を開いてください。",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loopbackRequest は、この端末からの接続か（接続元が loopback か・開いた名前が localhost・127.0.0.1・::1 か）を返す。
// 転送のヘッダー（X-Forwarded-For など）は見ない（同じ LAN のほかの PC から、名前やヘッダーを変えて通れないように）。
func loopbackRequest(r *http.Request) (fromLocal, localName bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	fromLocal = err == nil && ip != nil && ip.IsLoopback()
	name := r.Host
	if h, _, err := net.SplitHostPort(name); err == nil {
		name = h
	}
	name = strings.Trim(name, "[]")
	localName = strings.EqualFold(name, "localhost") || name == "127.0.0.1" || name == "::1"
	return fromLocal, localName
}

func (s *StorageSetup) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"setup_completed":  false,
		"authenticated":    false,
		"storage_required": true,
		"branding": map[string]any{
			"display_name": s.opt.Brand.DisplayName,
			"short_name":   s.opt.Brand.ShortName,
			"theme_color":  s.opt.Brand.ThemeColor,
			"tagline":      s.opt.Brand.Tagline,
		},
		"version": s.opt.Version,
	}
	for k, v := range serverClock() {
		out[k] = v
	}
	// 会社のデータの全消去のあとの、はじめての起動: 結果（消したもの・残したもの・バックアップの場所）を出す
	if res, err := erase.ReadResult(s.opt.Store.ControlDir); err == nil && res != nil {
		out["erase_result"] = res
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// handleDismissEraseResult は、全消去の結果を確かめ終えたら片付ける（次から出さない）。
func (s *StorageSetup) handleDismissEraseResult(w http.ResponseWriter, r *http.Request) error {
	if err := erase.DismissResult(s.opt.Store.ControlDir); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *StorageSetup) handleInitial(w http.ResponseWriter, r *http.Request) {
	pickerOK, pickerWhy := s.opt.FolderPicker != nil, ""
	if !pickerOK {
		pickerWhy = "この起動では、フォルダを選ぶ窓を使いません。"
	} else if s.opt.FolderPickerAvailable != nil {
		pickerOK, pickerWhy = s.opt.FolderPickerAvailable()
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"default_path": s.opt.DefaultRoot,
		"candidates":   datalocation.Candidates(s.opt.System, s.opt.Volumes, s.opt.DefaultRoot, s.opt.Suffix),
		"program_dir":  s.opt.ProgramDir,
		"folders":      []string{"database", "attachments", "shared-documents", "mail-attachments", "backups"},
		// この端末の画面に、フォルダを選ぶ窓を出せるか
		"folder_picker": map[string]any{"available": pickerOK, "reason": pickerWhy},
	})
}

type pickFolderRequest struct {
	// Purpose は、何のフォルダを選ぶか（data: 業務データの場所・backup: バックアップを保管したフォルダ）
	Purpose string `json:"purpose"`
	// Start は、はじめに開くフォルダ（空なら Windows の既定）
	Start string `json:"start"`
}

// handlePickFolder は、この端末の画面に、Windows のフォルダを選ぶ窓を出して、選ばれたフォルダを返す（確かめは、いつもの「確かめる」で行う）。
func (s *StorageSetup) handlePickFolder(w http.ResponseWriter, r *http.Request) error {
	var req pickFolderRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	title := "業務データの保存場所にするフォルダを選んでください（新しいフォルダか、空のフォルダ）"
	if req.Purpose == "backup" {
		title = "バックアップを保管したフォルダを選んでください（外付けの媒体など）"
	}
	allowLongResponse(w, pickerTimeout+time.Minute)
	res, timedOut, err := pickFolder(r.Context(), s.opt.FolderPicker, s.opt.FolderPickerAvailable,
		folderpick.Options{Title: title, StartDir: strings.TrimSpace(req.Start), OKLabel: "このフォルダにする"})
	if err != nil {
		return err
	}
	if !res.Canceled && req.Purpose == "backup" {
		res.Path = normalizeBackupFolder(res.Path)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": res.Path, "canceled": res.Canceled, "timed_out": timedOut})
	return nil
}

// normalizeBackupFolder は、バックアップを保管したフォルダを整える（世代の置き場のフォルダ gyomu-store そのものを選んだときは、ひとつ上）。
func normalizeBackupFolder(dir string) string {
	d := strings.TrimSpace(dir)
	if d == "" {
		return d
	}
	if strings.EqualFold(filepath.Base(filepath.Clean(d)), backup.StoreFolderName) {
		return filepath.Dir(filepath.Clean(d))
	}
	return d
}

type storagePathRequest struct {
	Path string `json:"path"`
	// UseExisting は、選んだフォルダにある前の業務データを引き継ぐこと（はじめての起動だけ）
	UseExisting bool `json:"use_existing"`
}

// handleCheck は、選んだ場所に使えるかを確かめる（何も残さない）。前の業務データがあれば、そのことも返す。
func (s *StorageSetup) handleCheck(w http.ResponseWriter, r *http.Request) error {
	var req storagePathRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ex := s.opt.Store.Inspect(req.Path)
	chk := datalocation.Check(req.Path, datalocation.Options{System: s.opt.System, Existing: ex.Usable})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"check": chk, "existing": ex})
	return nil
}

// handleChoose は、保存場所を決める（新しく作る・前の業務データを引き継ぐ）。決めたら Chosen へ知らせる。
func (s *StorageSetup) handleChoose(w http.ResponseWriter, r *http.Request) error {
	var req storagePathRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return &httpx.APIError{Status: http.StatusConflict, Code: "storage_already_chosen",
			Message: "業務データの保存場所は、もう決まっています。", Remedy: "画面を再読み込みしてください。"}
	}
	ex := s.opt.Store.Inspect(req.Path)
	switch {
	case ex.Usable && !req.UseExisting:
		return &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_has_data",
			Message: "選んだフォルダには、前に使っていた業務データがあります。",
			Remedy:  "そのデータを引き継いで使うか、別の空のフォルダを選んでください。"}
	case req.UseExisting && !ex.Usable:
		msg := ex.Message
		if msg == "" {
			msg = "選んだフォルダに、引き継げる業務データがありません。"
		}
		return &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_no_data",
			Message: msg, Remedy: "前の業務データのフォルダ（data-location.json があるフォルダ）を選んでください。"}
	}
	chk := datalocation.Check(req.Path, datalocation.Options{System: s.opt.System, Existing: req.UseExisting})
	if !chk.OK {
		return &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_not_usable",
			Message: "この場所は、業務データの保存場所に使えません。", Remedy: strings.Join(chk.Problems(), "\n")}
	}
	var (
		loc datalocation.Location
		err error
	)
	if req.UseExisting {
		loc, err = s.opt.Store.Reconnect(chk.Path)
	} else {
		loc, err = s.opt.Store.Initialize(chk.Path)
	}
	if err != nil {
		return &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_not_usable",
			Message: err.Error(), Remedy: "別の場所を選ぶか、フォルダの権限を確かめてください。"}
	}
	s.done = true
	msg := "業務データの保存場所を決めました。準備ができるまで、数秒お待ちください。"
	if req.UseExisting {
		msg = "前に使っていた業務データを引き継ぎます。準備ができるまで、数秒お待ちください。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "root": loc.Root, "reconnected": req.UseExisting, "restarting": true, "message": msg,
	})
	s.chosen <- StorageChoice{Location: loc, Reconnected: req.UseExisting}
	return nil
}

// ---------------------------------------------------------------------------
// バックアップから始める（元の親機が壊れた・新しい PC へ移る）
//   1. 業務データの場所を決める（保存場所の決まりと同じ守り。新しいフォルダか、空のフォルダだけ）
//   2. バックアップを保管したフォルダ（外付けの媒体など）を開いて、バックアップを選ぶ（世代の置き場・前の形式の 1 つのファイル）
//   3. 確かめる（この PC の鍵はまだ無いため、暗号化していないものの真正性は「確かめられない」。利用者が確かめたうえで進める）
//   4. 決めた場所の作業領域へ展開して確かめ、保存場所を決めて、いつもの起動へ（DB を開く前に置き、整合性と件数を確かめる → DB の移行 →
//      この PC に結び付くものを作り直す。internal/recovery）
// ---------------------------------------------------------------------------

type restoreListRequest struct {
	Dir string `json:"dir"`
}

// handleRestoreList は、選んだフォルダ（外付けの媒体など）のバックアップを並べる（何も書かない）。
// 世代の置き場のフォルダ（gyomu-store）そのものを選んだときは、ひとつ上のフォルダを見る。
func (s *StorageSetup) handleRestoreList(w http.ResponseWriter, r *http.Request) error {
	var req restoreListRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	dir := normalizeBackupFolder(req.Dir)
	list, err := backup.ListDir(dir)
	if err != nil {
		return backupAPIError(err)
	}
	if list == nil {
		list = []backup.Archive{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "dir": strings.TrimSpace(dir)})
	return nil
}

type restoreStartRequest struct {
	// Path は業務データの場所（新しいフォルダか、空のフォルダ）
	Path string `json:"path"`
	// Backup は選んだバックアップのファイル（ドライブ名から始まる場所）
	Backup           string `json:"backup"`
	Passphrase       string `json:"passphrase"`
	AcceptUnverified bool   `json:"accept_unverified"`
}

// restorePlace は、「バックアップから始める」の業務データの場所を確かめる（保存場所の決まりと同じ守り。前のデータがある場所は断る）。
func (s *StorageSetup) restorePlace(path string) (datalocation.Result, error) {
	chk := datalocation.Check(path, datalocation.Options{System: s.opt.System})
	if !chk.OK {
		return chk, &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_not_usable",
			Message: "この場所は、業務データの保存場所に使えません。", Remedy: strings.Join(chk.Problems(), "\n")}
	}
	if ex := s.opt.Store.Inspect(chk.Path); ex.Found {
		return chk, &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_has_data",
			Message: "選んだフォルダには、前に使っていた業務データがあります。",
			Remedy:  "バックアップから始めるときは、新しいフォルダか、空のフォルダを選んでください。"}
	}
	return chk, nil
}

// handleRestoreInspect は、選んだバックアップを確かめる（暗号化したものは決めた場所の作業領域で確かめ、何も残さない）。
func (s *StorageSetup) handleRestoreInspect(w http.ResponseWriter, r *http.Request) error {
	var req restoreStartRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	chk, err := s.restorePlace(req.Path)
	if err != nil {
		return err
	}
	res, err := backup.InspectFile(r.Context(), req.Backup, req.Passphrase, chk.Path)
	if err != nil {
		return backupAPIError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// handleRestoreStart は、バックアップから始める（決めた場所へ展開して確かめ、保存場所を決めて、いつもの起動へ進める）。
func (s *StorageSetup) handleRestoreStart(w http.ResponseWriter, r *http.Request) error {
	var req restoreStartRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return &httpx.APIError{Status: http.StatusConflict, Code: "storage_already_chosen",
			Message: "業務データの保存場所は、もう決まっています。", Remedy: "画面を再読み込みしてください。"}
	}
	chk, err := s.restorePlace(req.Path)
	if err != nil {
		return err
	}
	prep, err := backup.PrepareStartFromBackup(r.Context(), backup.StartOptions{
		ArchivePath: req.Backup, Passphrase: req.Passphrase, AcceptUnverified: req.AcceptUnverified,
		DataDir: chk.Path, RestoreFileCheck: s.opt.RestoreFileCheck,
	})
	if err != nil {
		return backupAPIError(err)
	}
	loc, err := s.opt.Store.Initialize(chk.Path)
	if err != nil {
		_ = backup.CancelPendingRestoreAt(chk.Path)
		return &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_not_usable",
			Message: err.Error(), Remedy: "別の場所を選ぶか、フォルダの権限を確かめてください。"}
	}
	s.done = true
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "root": loc.Root, "reconnected": false, "restored": true, "restarting": true,
		"authenticity": prep.Authenticity,
		"message": "バックアップ「" + filepath.Base(req.Backup) + "」から始めます。戻して確かめ終えるまで、しばらくお待ちください" +
			"（データの大きさによっては数分かかります）。終わったら、元の PC の管理者のログイン ID とパスワードでログインしてください。",
	})
	s.chosen <- StorageChoice{Location: loc, Restored: true}
	return nil
}
