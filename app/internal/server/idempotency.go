package server

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"strconv"
	"sync"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
)

// 二重処理を防ぐための補助
//
//   - 登録（作る操作）は、サービスが登録と同じトランザクションで送信の識別子（request_key）を控える
//     （biz.LookupRequestKey / biz.SaveRequestKey）。同じ人の同じ識別子は、新しく作らずに最初の結果を返す
//   - 状態を変える操作（発行・承認・取消・申請など）は actionOnce で包む。どれも「いまの状態」を確かめてから
//     変えるため、押し直しても 2 回目は起きない（断られる）。actionOnce は、同じ人・同じ操作・同じ対象の
//     押し直しを「前の操作で済んでいます」（replay）として成功で返す
//   - 押し直し（replay）の応答には X-Gyomu-Replay: 1 を付ける（wrap が要求ごとに印を用意し、replayWriter が付ける）。
//     登録の応答の本文にも replay: true を入れる（createdBody）

// replayHeader は、押し直しに前の結果を返した応答の印。
const replayHeader = "X-Gyomu-Replay"

// replayWriter は、要求の中で前の結果を返した（biz.MarkReplay）とき、応答に X-Gyomu-Replay: 1 を付ける。
type replayWriter struct {
	http.ResponseWriter
	mark        *biz.ReplayMark
	wroteHeader bool
}

func (w *replayWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		if w.mark.Replayed() {
			w.Header().Set(replayHeader, "1")
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *replayWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap は元の ResponseWriter を返す（http.ResponseController・ファイルの書き出しのため）。
func (w *replayWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// withReplayMark は要求に押し直しの印の置き場を作り、応答に印を付ける ResponseWriter を返す。
func withReplayMark(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request) {
	ctx, mark := biz.WithReplayMark(r.Context())
	return &replayWriter{ResponseWriter: w, mark: mark}, r.WithContext(ctx)
}

// decodeRequestKey は、本文の無い操作（取下げ・引当の解除など）の送信の識別子を読む。本文が無ければ空。
func decodeRequestKey(w http.ResponseWriter, r *http.Request) (string, error) {
	if r.ContentLength == 0 {
		return "", nil
	}
	var req requestKeyReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return "", err
	}
	return req.RequestKey, nil
}

// createdBody は登録の応答の本文に replay（前に作ったものを返したか）を入れる。
func createdBody(ctx context.Context, body map[string]any) map[string]any {
	body["replay"] = biz.Replayed(ctx)
	return body
}

// keyLocks は、同じ識別子の送信が同時に届いたとき（二度押し・時間切れのあとの押し直し）に、1 つずつ処理するための錠。
// 親機は 1 つのプロセスで動くため、プロセスの中の錠で足りる。
var keyLocks = &keyLockSet{m: map[string]*keyLock{}}

type keyLockSet struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

// lock は key の錠を取り、外す関数を返す。使い終わった錠は捨てる（覚えておく数が増え続けないように）。
func (s *keyLockSet) lock(key string) func() {
	s.mu.Lock()
	l := s.m[key]
	if l == nil {
		l = &keyLock{}
		s.m[key] = l
	}
	l.refs++
	s.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(s.m, key)
		}
		s.mu.Unlock()
	}
}

// actionOnce は、状態を変える操作 op を、同じ送信の識別子（key）では 1 回だけ行う。
//
// すでに同じ人・同じ操作（action）・同じ対象（targetID）で済んでいれば op を行わず replay = true を返す
// （応答に X-Gyomu-Replay: 1 が付く）。ほかの人の識別子・別の操作や対象に使われた識別子は断る（409）。
// 識別子が空なら、そのまま op を行う（古い画面・スクリプトとの互換。op は状態を確かめるため、それでも二重には起きない）。
//
// 控えは op のあとに別のトランザクションで書く（op はサービスが自分のトランザクションで行うため）。
// 画面が時間切れで通信を切っても控えられるよう、要求の取り消しとは切り離した文脈で書く。
// 万一控えられなくても、押し直しは状態の確かめで断られるだけで、二重には起きない。
func (s *Server) actionOnce(r *http.Request, key, action string, targetID int64, op func() error) (bool, error) {
	p := principalFrom(r.Context())
	if key == "" || p == nil {
		return false, op()
	}
	if err := biz.CheckRequestKey(key); err != nil {
		return false, err
	}
	ctx := r.Context()
	unlock := keyLocks.lock(key)
	defer unlock()

	found, err := biz.LookupActionKey(ctx, s.db.Read(), key, action, targetID, p.UserID)
	if err != nil {
		return false, err
	}
	if found {
		return true, nil
	}
	if err := op(); err != nil {
		return false, err
	}
	saveCtx := context.WithoutCancel(ctx)
	if err := s.db.Tx(saveCtx, func(tx *sql.Tx) error {
		return biz.SaveRequestKey(saveCtx, tx, key, action, targetID, p.UserID)
	}); err != nil {
		slog.Warn("送信の識別子を控えられませんでした（操作は済んでいます）",
			"action", action, "request_id", httpx.RequestIDFrom(ctx), "error", err)
	}
	return false, nil
}

// expectedUserHeader は、画面が「いまログインしているのはこの人」と思っている利用者の ID（状態を変える要求に付ける）。
const expectedUserHeader = "X-Gyomu-User"

// checkExpectedUser は、画面が思っている利用者と、いまのログインの利用者が同じかを確かめる。
//
// 同じブラウザの別のタブで別の人がログインし直すと、Cookie が入れ替わり、開いたままの画面の送信が
// 別の人の操作として登録・承認されてしまう。画面は状態を変える要求に X-Gyomu-User を付け、違えば断る（409 user_changed）。
// 付いていない要求（スクリプト・古い画面）は、これまでどおり受け付ける。
func checkExpectedUser(r *http.Request, p *rbac.Principal) error {
	want := r.Header.Get(expectedUserHeader)
	if want == "" || p == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	if want == strconv.FormatInt(p.UserID, 10) {
		return nil
	}
	return &httpx.APIError{
		Status: http.StatusConflict, Code: "user_changed",
		Message: "別の画面（タブ）で、ログインしている人が変わりました。この操作は行っていません。",
		Remedy:  "画面を再読み込みして、だれでログインしているかを確かめてから、もう一度操作してください。",
	}
}

// requireVersion は、画面から送られた版（読み込んだときの version）があるかを確かめる。
//
// 画面は変更・状態の変更のたびに、読み込んだときの版を送る。版の無い（0 の）要求を「確かめずに上書き」に
// しないため、断る（前は 0 なら競合を確かめずに通していた）。サービスの中から呼ぶ操作（取下げの連動・
// 練習用データの発行・確定）は、いまの状態を確かめてから行うため、サービスでは 0 を「確かめない」のまま残している。
func requireVersion(v int) error {
	if v > 0 {
		return nil
	}
	return &httpx.APIError{
		Status: http.StatusBadRequest, Code: "version_required",
		Message: "画面の情報（読み込んだときの版）が送られてこなかったため、操作しませんでした。",
		Remedy:  "画面を再読み込みしてから、もう一度操作してください。",
	}
}
