package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 画面の左上の表示（会社名か、会社のロゴ画像）
//
// 製品の見た目（branding パッケージ）とは別のもの。branding は製品の名前、ここで扱うのは
// 「その会社の名前・その会社のロゴ画像」である。
//
// 出すものの決め方（画面もこの順で決める。どこで欠けても左上が空白にならないように）
//  1. 「画像を表示」を選んでいて、読めるロゴ画像があれば、その画像
//  2. そうでなければ、登録した会社名
//  3. 会社名も空なら、製品名（session.branding.displayName）
//
// ロゴ画像は、受け取りの共通の口（filescan）を通し、置き場（storagequota）に置く。
// 添付・共有資料とまったく同じ道であり、ここで別の受け取り方・別の検査を作ってはならない。
// ---------------------------------------------------------------------------

// 左上に出すもの（company_brand.header_display）。
const (
	companyHeaderName = "name"
	companyHeaderLogo = "logo"
)

// companyLogoMaxBytes は、会社のロゴ画像 1 つの上限。左上に出すだけの画像なので小さくとる
// （大きな画像を置かせない・毎回の画面の表示を重くしないため）。
const companyLogoMaxBytes int64 = 2 << 20

// companyLogoFormats は、会社のロゴに登録できる形式。
//
// SVG は入れない。SVG は「絵の形をした文書」で、中に script を書ける（画面に出すと動きうる）ため。
// 受け取りの共通の口も、中身を確かめられる形式だけを通すので SVG はそこでも通らないが、
// ここでも入れないことをはっきりさせておく。
// GIF・WebP も入れない（左上に出すだけなら PNG・JPEG で足りる。受け付ける形式は少ないほど確かめやすい）。
var companyLogoFormats = filescan.FormatsByKey("png", "jpeg")

// companyLogoAllowedText は、登録できる形式の説明（画面とエラーの文に使う）。
const companyLogoAllowedText = "PNG・JPEG"

// companyLogoPolicy は、会社のロゴの形式の決まり。
var companyLogoPolicy = filescan.PolicyOf(companyLogoFormats).WithText(companyLogoAllowedText)

// companyLogoChannel は、検査の記録（file_scan）に残す経路。
// 日本語の名前は filescan.ChannelLabel が持つ（記録の画面に「会社のロゴ画像」と出る）。
const companyLogoChannel = filescan.ChannelCompanyLogo

// companyLogoScanTarget は、検査の記録に書き足す「登録した先」。
const companyLogoScanTarget = "company_logo"

// companyLogoOwner は、置いたファイルの記録（stored_file）の持ち主。会社に 1 つだけなので ID は 1。
var companyLogoOwner = storagequota.Owner{Kind: "company_logo", ID: 1}

// companyLogoCategory は、実体を置く場所の種類。共有資料と同じ場所に置く
// （バックアップ・保存場所の移動・照らし合わせの対象に、そのまま入るため。電子取引データの元ファイルも同じ）。
const companyLogoCategory = storagequota.CategorySharedDocuments

// companyLogoCSP は、画像を画面の中に出すときの Content-Security-Policy（共有資料の画像と同じ）。
const companyLogoCSP = "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; sandbox"

// companyBrandRoutes は、左上の表示の経路。
//
// 見るほう（GET）は、ログインしていればだれでも使える。左上はどの利用者の画面にも出るため、
// 会社情報を見る権限が無い人にも、会社名とロゴ画像だけは要る（会社情報のほかの項目は返さない）。
// 変えるほう（選び方・画像の登録・差し替え・削除）は、会社情報を変えられる人だけ。
func (s *Server) companyBrandRoutes() []route {
	return []route{
		{method: "GET", pattern: "/api/company/brand", handler: s.handleGetCompanyBrand, permission: permAuthenticatedOnly},
		{method: "PUT", pattern: "/api/company/brand", handler: s.handleUpdateCompanyBrand, permission: rbac.PermCompanyUpdate},
		{method: "GET", pattern: "/api/company/logo", handler: s.handleGetCompanyLogo, permission: permAuthenticatedOnly},
		{method: "POST", pattern: "/api/company/logo", handler: s.handleUploadCompanyLogo, permission: rbac.PermCompanyUpdate},
		{method: "DELETE", pattern: "/api/company/logo", handler: s.handleDeleteCompanyLogo, permission: rbac.PermCompanyUpdate},
	}
}

// companyBrand は、company_brand の 1 行と会社名（行が無ければ既定）。
type companyBrand struct {
	companyName string
	display     string
	storedName  string
	format      string
	contentType string
	origName    string
	size        int64
	sha256      string
	updatedAt   string
}

// hasLogo は、ロゴ画像を登録しているか（実体が読めるかは、渡すときに確かめる）。
func (b companyBrand) hasLogo() bool { return b.storedName != "" }

// showsLogo は、左上に画像を出す選び方で、画像も登録してあるか。
func (b companyBrand) showsLogo() bool { return b.display == companyHeaderLogo && b.hasLogo() }

// logoContentType は、渡すときの Content-Type。DB の値ではなく、確かめた形式から引き直す
// （DB が汚されても、画像として出せる形式しか名乗らない）。合わない形式なら空。
func (b companyBrand) logoContentType() string {
	f, ok := filescan.FormatByKey(b.format)
	if !ok {
		return ""
	}
	for _, allowed := range companyLogoFormats {
		if allowed.Key == f.Key {
			return f.ContentType
		}
	}
	return ""
}

// logoVersion は、画像の URL に付ける印（差し替えたら変わる。ブラウザが古い画像を出し続けないように）。
func (b companyBrand) logoVersion() string {
	if len(b.sha256) >= 12 {
		return b.sha256[:12]
	}
	return b.sha256
}

// readCompanyBrand は、会社名と左上の表示の設定を読む。行が無ければ既定（会社名を出す・画像なし）。
func (s *Server) readCompanyBrand(r *http.Request) (companyBrand, error) {
	b := companyBrand{display: companyHeaderName}
	var updatedAt sql.NullString
	err := s.db.Read().QueryRowContext(r.Context(), `
        SELECT c.name,
               COALESCE(b.header_display, 'name'), COALESCE(b.logo_stored_name, ''), COALESCE(b.logo_format, ''),
               COALESCE(b.logo_content_type, ''), COALESCE(b.logo_original_name, ''), COALESCE(b.logo_size_bytes, 0),
               COALESCE(b.logo_sha256, ''), b.logo_updated_at
        FROM company c LEFT JOIN company_brand b ON b.company_id = c.id
        WHERE c.id = 1`).
		Scan(&b.companyName, &b.display, &b.storedName, &b.format, &b.contentType, &b.origName, &b.size, &b.sha256, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// 会社情報がまだ無い（初期設定の途中）。左上は製品名のままにする
		return b, nil
	}
	if err != nil {
		return companyBrand{}, err
	}
	b.updatedAt = updatedAt.String
	if b.display != companyHeaderLogo {
		b.display = companyHeaderName
	}
	return b, nil
}

// companyBrandDTO は、画面に返す左上の表示の状態。会社情報のほかの項目（住所・登録番号など）は入れない。
type companyBrandDTO struct {
	// Display は選び方（name = 会社名・logo = 会社のロゴ画像）
	Display string `json:"display"`
	// CompanyName は登録した会社名（空のこともある）
	CompanyName string `json:"company_name"`
	// HasLogo は画像を登録しているか。ShowsLogo は、いまの選び方で実際に画像が出るか
	HasLogo   bool `json:"has_logo"`
	ShowsLogo bool `json:"shows_logo"`
	// LogoVersion は、画像の URL に付ける印（差し替えたら変わる。画像が無ければ空）
	LogoVersion      string `json:"logo_version"`
	LogoOriginalName string `json:"logo_original_name"`
	LogoSizeBytes    int64  `json:"logo_size_bytes"`
	LogoContentType  string `json:"logo_content_type"`
	LogoUpdatedAt    string `json:"logo_updated_at"`
	// Limits は、登録できる画像の決まり（画面の案内に使う）
	Limits companyLogoLimits `json:"limits"`
}

type companyLogoLimits struct {
	MaxBytes    int64    `json:"max_bytes"`
	MaxLabel    string   `json:"max_label"`
	AllowedExt  []string `json:"allowed_ext"`
	AllowedText string   `json:"allowed_text"`
}

func companyBrandResponse(b companyBrand) companyBrandDTO {
	out := companyBrandDTO{
		Display:          b.display,
		CompanyName:      b.companyName,
		HasLogo:          b.hasLogo(),
		ShowsLogo:        b.showsLogo(),
		LogoOriginalName: b.origName,
		LogoSizeBytes:    b.size,
		LogoContentType:  b.logoContentType(),
		LogoUpdatedAt:    b.updatedAt,
		Limits: companyLogoLimits{
			MaxBytes:    companyLogoMaxBytes,
			MaxLabel:    byteLabel(companyLogoMaxBytes),
			AllowedExt:  companyLogoPolicy.AllowedExts(),
			AllowedText: companyLogoAllowedText,
		},
	}
	if out.HasLogo {
		out.LogoVersion = b.logoVersion()
	}
	return out
}

func (s *Server) writeCompanyBrand(w http.ResponseWriter, r *http.Request, status int) error {
	b, err := s.readCompanyBrand(r)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, status, companyBrandResponse(b))
	return nil
}

func (s *Server) handleGetCompanyBrand(w http.ResponseWriter, r *http.Request) error {
	return s.writeCompanyBrand(w, r, http.StatusOK)
}

// handleUpdateCompanyBrand は、左上に出すものの選び方を変える。
//
// 画像をまだ登録していないのに「画像を表示」を選ぶこともできる（左上は会社名のまま出る）。
// 先に選んでから画像を登録する、という順でも困らないようにするため。
func (s *Server) handleUpdateCompanyBrand(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req struct {
		Display string `json:"display"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	display := strings.TrimSpace(req.Display)
	if display != companyHeaderName && display != companyHeaderLogo {
		return httpx.UnprocessableEntity("左上に出すものを選んでください。").
			WithField("display", "「会社名を表示」か「会社画像を表示」を選んでください。")
	}

	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := ensureCompanyExists(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO company_brand (company_id, header_display, updated_at, updated_by)
            VALUES (1, ?, ?, ?)
            ON CONFLICT(company_id) DO UPDATE SET
                header_display = excluded.header_display, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			display, timeutil.NowString(), p.UserID); err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "company"
		if display == companyHeaderLogo {
			e.Summary = "画面の左上の表示を「会社画像」に変えました"
		} else {
			e.Summary = "画面の左上の表示を「会社名」に変えました"
		}
		e.Detail = map[string]any{"header_display": display}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	return s.writeCompanyBrand(w, r, http.StatusOK)
}

// ensureCompanyExists は、会社情報の行があることを確かめる（company_brand は company を参照するため）。
func ensureCompanyExists(ctx context.Context, tx *sql.Tx) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM company WHERE id = 1`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return httpx.NotFound("会社情報")
	}
	return nil
}

// handleUploadCompanyLogo は、会社のロゴ画像を登録・差し替えする。
//
// 受け取りは添付ファイルとまったく同じ道を通る（隔離の場所に書く → 名前・大きさ・形式を確かめる →
// ウイルスの検査 → 安全なものだけを置き場に置く）。
// 前の画像は、差し替えが決まった時点で完全に消す（左上に出すのは 1 つだけ。使用量も戻す）。
func (s *Server) handleUploadCompanyLogo(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	if s.fileScan == nil || s.files == nil {
		return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "file_storage_unavailable",
			Message: "ファイルの置き場を使えないため、画像を受け付けませんでした。", Remedy: "管理者にお知らせください。"}
	}

	// 上限より少し大きい値で頭打ちにし、極端に大きい送信でメモリやディスクを使い切らないようにする
	r.Body = http.MaxBytesReader(w, r.Body, companyLogoMaxBytes+(1<<20))
	tooLarge := httpx.BadRequest(
		fmt.Sprintf("画像を受け取れませんでした。%s までの画像を登録できます。", byteLabel(companyLogoMaxBytes)),
		"画像の大きさをご確認ください。")

	mr, err := r.MultipartReader()
	if err != nil {
		return httpx.BadRequest("画像を受け取れませんでした（送り方が正しくありません）。", "画面から操作し直してください。")
	}
	// 置き場を使えるか・容量の上限に達していないかは、中身を受け取る前に確かめる
	if err := s.files.Admit(ctx, r.ContentLength); err != nil {
		if e := fileStorageError(r, err); e != nil {
			return e
		}
		return err
	}

	var file *multipart.Part
	for file == nil {
		part, err := mr.NextPart()
		var mbe *http.MaxBytesError
		switch {
		case errors.Is(err, io.EOF):
			return httpx.BadRequest("画像が選ばれていません。", "「ファイルを選ぶ」から画像を指定してください。")
		case errors.As(err, &mbe):
			return tooLarge
		case err != nil:
			return fileIntakeError(r, filescan.ErrInterrupted, "", "file")
		}
		if part.FormName() == "file" {
			if part.FileName() == "" {
				_ = part.Close()
				return httpx.BadRequest("画像が選ばれていません。", "「ファイルを選ぶ」から画像を指定してください。")
			}
			file = part
			continue
		}
		_ = part.Close()
	}
	defer func() { _ = file.Close() }()

	scanned, err := s.fileScan.Receive(ctx, filescan.Request{
		Name: file.FileName(), Body: file, MaxBytes: companyLogoMaxBytes,
		Policy: companyLogoPolicy, Channel: companyLogoChannel, Actor: fileActor(r),
	})
	if err != nil {
		return companyLogoIntakeError(r, err, file.FileName(), tooLarge)
	}
	kept, err := s.files.Keep(ctx, scanned, storagequota.KeepInput{
		Category: companyLogoCategory, ContentType: scanned.Format.ContentType, Now: time.Now(),
	})
	if err != nil {
		return companyLogoIntakeError(r, err, file.FileName(), tooLarge)
	}

	now := timeutil.NowString()
	uid := p.UserID
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := ensureCompanyExists(ctx, tx); err != nil {
			return err
		}
		// 前の画像は完全に消す（実体は確定のあとに置き場から消える。使用量も戻る）
		if _, err := s.files.Purge(ctx, tx, companyLogoOwner); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO company_brand (company_id, logo_stored_name, logo_format, logo_content_type, logo_original_name,
                                       logo_size_bytes, logo_sha256, logo_updated_at, logo_updated_by, updated_at, updated_by)
            VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(company_id) DO UPDATE SET
                logo_stored_name = excluded.logo_stored_name, logo_format = excluded.logo_format,
                logo_content_type = excluded.logo_content_type, logo_original_name = excluded.logo_original_name,
                logo_size_bytes = excluded.logo_size_bytes, logo_sha256 = excluded.logo_sha256,
                logo_updated_at = excluded.logo_updated_at, logo_updated_by = excluded.logo_updated_by,
                updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			kept.StoredName, scanned.Format.Key, scanned.Format.ContentType, scanned.Name,
			scanned.Size, scanned.SHA256, now, uid, now, uid); err != nil {
			return err
		}
		if err := kept.Commit(ctx, tx, companyLogoOwner, scanned.Name, &uid); err != nil {
			return err
		}
		if err := filescan.Link(ctx, tx, scanned.ScanID, companyLogoScanTarget, companyLogoOwner.ID); err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "company"
		e.Summary = fmt.Sprintf("会社の画像「%s」を登録しました", scanned.Name)
		e.Detail = map[string]any{"size_bytes": scanned.Size, "format": scanned.Format.Key, "sha256": scanned.SHA256}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		// 置いたが登録できなかった画像は片付ける（記録も使用量も残さない）
		kept.Abandon(ctx)
		if e := fileStorageError(r, err); e != nil {
			return e
		}
		return err
	}
	return s.writeCompanyBrand(w, r, http.StatusOK)
}

// companyLogoIntakeError は、受け取りで断ったことを応答にする（添付ファイルと同じ整え方）。
func companyLogoIntakeError(r *http.Request, err error, name string, tooLarge *httpx.APIError) error {
	var mbe *http.MaxBytesError
	switch {
	case filescan.IsRejection(err):
		// 名前・大きさ・形式で断った（利用者が直せる理由。だれに見せてもよい）
		return httpx.UnprocessableEntity(err.Error()).
			WithField("file", fmt.Sprintf("%s の画像をお試しください。", companyLogoAllowedText))
	case errors.As(err, &mbe):
		return tooLarge
	}
	// ウイルスの検査で受け付けなかった（一般の利用者には理由の詳しいことを出さない）・空き容量・通信の切れ・置き場
	if e := fileIntakeError(r, err, name, "file"); e != nil {
		return e
	}
	return err
}

// handleDeleteCompanyLogo は、会社のロゴ画像を消す（左上は会社名に戻る）。
//
// 選び方（画像を表示）は変えない。もう一度画像を登録すれば、そのまま画像が出る。
func (s *Server) handleDeleteCompanyLogo(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	b, err := s.readCompanyBrand(r)
	if err != nil {
		return err
	}
	if !b.hasLogo() {
		return httpx.NotFound("会社の画像")
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if s.files != nil {
			if _, err := s.files.Purge(ctx, tx, companyLogoOwner); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE company_brand SET
                logo_stored_name = '', logo_format = '', logo_content_type = '', logo_original_name = '',
                logo_size_bytes = 0, logo_sha256 = '', logo_updated_at = NULL, logo_updated_by = NULL,
                updated_at = ?, updated_by = ?
            WHERE company_id = 1 AND logo_stored_name <> ''`, timeutil.NowString(), p.UserID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			// ほかの人が先に消した
			return httpx.NotFound("会社の画像")
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "company"
		e.Summary = fmt.Sprintf("会社の画像「%s」を削除しました", b.origName)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	return s.writeCompanyBrand(w, r, http.StatusOK)
}

// handleGetCompanyLogo は、会社のロゴ画像を渡す（画面の左上と、会社情報の画面に出す）。
//
// 画像が無い・記録がほかの会社のもの・実体が読めないときは 404 を返す。画面はそのとき会社名に戻す
// （左上が空白にならないように）。置き場の鍵は、いまの会社の記録からだけ引く（保存名を要求で受け取らない）。
func (s *Server) handleGetCompanyLogo(w http.ResponseWriter, r *http.Request) error {
	b, err := s.readCompanyBrand(r)
	if err != nil {
		return err
	}
	ct := b.logoContentType()
	if !b.hasLogo() || ct == "" || s.files == nil {
		return httpx.NotFound("会社の画像")
	}
	// 置き場の記録が、いまの会社・共有資料の種類・同じ保存名のものかを確かめてから渡す
	loc, err := s.files.Locate(r.Context(), companyLogoCategory, b.storedName)
	if err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			return httpx.NotFound("会社の画像")
		}
		return fileStorageReadError(err)
	}
	if loc.Legacy || loc.Key == "" {
		// 置いたファイルの記録が無い（DB だけを戻したときなど）。画像は出さず、会社名に戻してもらう
		return httpx.NotFound("会社の画像")
	}
	opts := filestore.ServeOptions{ContentType: ct, Disposition: inlineDisposition(b.origName), CSP: companyLogoCSP, Size: b.size}
	if err := filestore.Serve(w, r, s.files.Store(), loc.Key, opts); err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			return httpx.NotFound("会社の画像")
		}
		return fileStorageReadError(err)
	}
	return nil
}
