package integrations

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/integrations/mockapi"
	"gyomu/app/internal/rbac"
)

// connect は、まねたサーバーへの連携を作り、認可まで済ませる。
func connect(t *testing.T, e *env, mock *mockapi.Server, provider string) *Connection {
	t.Helper()
	ctx := context.Background()
	e.svc.SetHTTP(mock.Client())
	id, err := e.svc.SaveConnection(ctx, ConnectionInput{
		Provider: provider, Name: "試験", ClientID: "client-1", ClientSecret: "secret-1",
		RedirectURI: "https://example.test/callback", AuthBase: mock.AuthBase(), APIBase: mock.URL(),
	}, e.actor())
	if err != nil {
		t.Fatalf("連携の設定を保存できません: %v", err)
	}
	start, err := e.svc.StartAuthorization(ctx, id, e.actor())
	if err != nil {
		t.Fatalf("認可を始められません: %v", err)
	}
	u, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("PKCE が付いていません: %s", start.URL)
	}
	if q.Get("state") != start.State {
		t.Fatalf("state が合いません: %s", start.URL)
	}
	mock.IssueCode("code-1", q.Get("code_challenge"))
	c, err := e.svc.CompleteAuthorization(ctx, id, start.State, "code-1", e.actor())
	if err != nil {
		t.Fatalf("認可を終えられません: %v", err)
	}
	if c.Status != "connected" || !c.HasAccessToken || !c.HasRefreshToken {
		t.Fatalf("つながっていません: %+v", c)
	}
	return c
}

// 認可（PKCE つき）・トークンの封・state の使い回しの拒否。
func TestOAuthAuthorizationAndTokenSealing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mock := mockapi.New()
	defer mock.Close()
	c := connect(t, e, mock, ProviderFreeeHR)

	// 相手が返したトークンが、そのまま DB に残っていないこと（封をして保存する）
	var accessSealed, refreshSealed, secretSealed string
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT access_token_sealed, refresh_token_sealed, client_secret_sealed FROM integration_connection WHERE id = ?`,
		c.ID).Scan(&accessSealed, &refreshSealed, &secretSealed); err != nil {
		t.Fatal(err)
	}
	token := mock.AccessToken()
	if token == "" {
		t.Fatal("まねたサーバーがトークンを出していません")
	}
	if strings.Contains(accessSealed, token) {
		t.Error("アクセストークンが、そのまま保存されています")
	}
	if strings.Contains(refreshSealed, "refresh-") {
		t.Error("リフレッシュトークンが、そのまま保存されています")
	}
	if strings.Contains(secretSealed, "secret-1") {
		t.Error("クライアントシークレットが、そのまま保存されています")
	}
	// 画面へ返す中身にトークンが混ざらないこと
	if c.ClientID != "client-1" || !c.HasClientSecret {
		t.Errorf("設定の状態が違います: %+v", c)
	}

	// 同じ state・認可コードはもう使えない
	if _, err := e.svc.CompleteAuthorization(ctx, c.ID, "でたらめな state", "code-1", e.actor()); err == nil {
		t.Error("知らない state を受け付けました")
	}
	// 本物の接続を確かめるまで「連携済み」とは書かない
	if c.Verified {
		t.Error("本物の接続を確かめていないのに verified です")
	}
	if !strings.Contains(c.Notice, "本物の接続は未確認") {
		t.Errorf("正直な案内が出ていません: %q", c.Notice)
	}
}

// 認可の state が違う・PKCE の検証子が合わないときは、トークンをもらわない。
func TestOAuthRefusesWrongPKCE(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mock := mockapi.New()
	defer mock.Close()
	e.svc.SetHTTP(mock.Client())
	id, err := e.svc.SaveConnection(ctx, ConnectionInput{
		Provider: ProviderFreeeHR, ClientID: "client-1", RedirectURI: "https://example.test/callback",
		AuthBase: mock.AuthBase(), APIBase: mock.URL()}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	start, err := e.svc.StartAuthorization(ctx, id, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	// 相手が、別の検証子で作った challenge を持っている＝こちらの検証子では通らない
	mock.IssueCode("code-1", mockapi.Challenge("べつの検証子"))
	if _, err := e.svc.CompleteAuthorization(ctx, id, start.State, "code-1", e.actor()); err == nil {
		t.Fatal("PKCE が合わないのにトークンを受け取りました")
	}
	c, err := e.svc.ConnectionByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if c.HasAccessToken {
		t.Error("失敗したのにトークンを保存しています")
	}
}

// https でない入口は断る（暗号化されない通信で秘密を送らない）。
func TestConnectionRequiresHTTPS(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.SaveConnection(context.Background(), ConnectionInput{
		Provider: ProviderFreeeHR, ClientID: "c", RedirectURI: "http://example.test/callback"}, e.actor())
	var ve *biz.ValidationError
	if err == nil || !asValidationErr(err, &ve) || ve.Fields["redirect_uri"] == "" {
		t.Fatalf("http の戻り先を受け付けました: %v", err)
	}
}

func asValidationErr(err error, dst **biz.ValidationError) bool {
	v, ok := err.(*biz.ValidationError)
	if ok {
		*dst = v
	}
	return ok
}

// 公式の条件が確かめられていないつなぎ先には、設定を作らせない。
func TestConnectionRefusesUnavailableProvider(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{ProviderMFPayroll, ProviderYayoi, ProviderBugyo} {
		_, err := e.svc.SaveConnection(context.Background(), ConnectionInput{
			Provider: p, ClientID: "c", RedirectURI: "https://example.test/cb"}, e.actor())
		if !biz.IsCode(err, "integration_not_available") {
			t.Errorf("%s の設定を作れてしまいました: %v", p, err)
		}
	}
}

// 送信: 締めた月だけ・冪等の鍵で二重送信を防ぐ・相手側の ID を残す。
func TestSendPayrollIdempotent(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"), openMonth(2, "E002", "鈴木 花子"))
	mock := mockapi.New()
	defer mock.Close()
	c := connect(t, e, mock, ProviderFreeeHR)

	in := SendInput{ConnectionID: c.ID, Kind: "payroll", Period: "2026-08"}
	pv, err := e.svc.PreviewSend(ctx, rbac.Visibility{All: true}, in)
	if err != nil {
		t.Fatal(err)
	}
	// 社員コードの対応付けが無いうちは送れない
	if pv.Sendable != 0 {
		t.Fatalf("対応付けが無いのに送れることになっています: %+v", pv)
	}
	if err := e.svc.SaveEmployeeMaps(ctx, c.ID,
		[]EmployeeMap{{EmployeeID: 1, RemoteID: "9001"}}, e.actor()); err != nil {
		t.Fatal(err)
	}
	pv, err = e.svc.PreviewSend(ctx, rbac.Visibility{All: true}, in)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Sendable != 1 || pv.Blocked != 1 {
		t.Fatalf("送れる人・送れない人の数が違います: %+v", pv)
	}
	in.IdempotencyKey = pv.IdempotencyKey

	b, err := e.svc.Send(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != "done" || b.OKCount != 1 || b.NGCount != 0 {
		t.Fatalf("送信の結果が違います: %+v", b)
	}
	var sent int
	for _, r := range mock.Received() {
		if strings.Contains(r.Path, "/work_record_summaries/") {
			sent++
			if r.IdemKey == "" {
				t.Error("冪等の鍵を付けていません")
			}
			if v, _ := r.Body["total_working_time_mins"].(float64); int(v) != 10200 {
				t.Errorf("時間が分で送られていません: %v", r.Body["total_working_time_mins"])
			}
		}
	}
	if sent != 1 {
		t.Fatalf("送った回数が %d です（1 のはず）", sent)
	}
	if b.Items[0].RemoteID == "" {
		t.Error("相手側の ID を残していません")
	}
	if !b.Mock {
		t.Error("模擬のサーバーへ送ったことを記録していません")
	}

	// 同じ鍵でもう一度送っても、相手へは送らない
	again, err := e.svc.Send(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != b.ID {
		t.Errorf("同じ鍵なのに新しい送信を作りました: %d / %d", again.ID, b.ID)
	}
	sent = 0
	for _, r := range mock.Received() {
		if strings.Contains(r.Path, "/work_record_summaries/") {
			sent++
		}
	}
	if sent != 1 {
		t.Errorf("二重に送りました（%d 回）", sent)
	}
}

// 部分失敗と再試行: 送り直せる失敗（500）だけをもう一度送る。
func TestSendPartialFailureAndRetry(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"), closedMonth(2, "E002", "鈴木 花子"))
	mock := mockapi.New()
	defer mock.Close()
	c := connect(t, e, mock, ProviderFreeeHR)
	if err := e.svc.SaveEmployeeMaps(ctx, c.ID,
		[]EmployeeMap{{EmployeeID: 1, RemoteID: "9001"}, {EmployeeID: 2, RemoteID: "9002"}}, e.actor()); err != nil {
		t.Fatal(err)
	}
	mock.FailNext(1, http.StatusInternalServerError)

	in := SendInput{ConnectionID: c.ID, Kind: "payroll", Period: "2026-08"}
	pv, err := e.svc.PreviewSend(ctx, rbac.Visibility{All: true}, in)
	if err != nil {
		t.Fatal(err)
	}
	in.IdempotencyKey = pv.IdempotencyKey
	b, err := e.svc.Send(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != "partial" || b.OKCount != 1 || b.NGCount != 1 {
		t.Fatalf("部分失敗になっていません: %+v", b)
	}
	var failed *SendItem
	for i := range b.Items {
		if b.Items[i].Status == "failed" {
			failed = &b.Items[i]
		}
	}
	if failed == nil || !failed.Retryable || failed.ErrorCode != "server_error" {
		t.Fatalf("送り直せる失敗として残していません: %+v", b.Items)
	}
	if failed.RetryAfterSeconds <= 0 {
		t.Errorf("送り直すまでの時間を知らせていません: %+v", failed)
	}

	retried, err := e.svc.RetryBatch(ctx, rbac.Visibility{All: true}, b.ID, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if retried.Status != "done" || retried.OKCount != 2 {
		t.Fatalf("送り直しで終わっていません: %+v", retried)
	}
}

// レート制限（429）は、送り直せる失敗として残す。
func TestSendRateLimited(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"))
	mock := mockapi.New()
	defer mock.Close()
	c := connect(t, e, mock, ProviderFreeeHR)
	if err := e.svc.SaveEmployeeMaps(ctx, c.ID, []EmployeeMap{{EmployeeID: 1, RemoteID: "9001"}}, e.actor()); err != nil {
		t.Fatal(err)
	}
	mock.FailNext(1, http.StatusTooManyRequests)
	in := SendInput{ConnectionID: c.ID, Kind: "payroll", Period: "2026-08"}
	pv, _ := e.svc.PreviewSend(ctx, rbac.Visibility{All: true}, in)
	in.IdempotencyKey = pv.IdempotencyKey
	b, err := e.svc.Send(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != "failed" || b.Items[0].ErrorCode != "rate_limited" || !b.Items[0].Retryable {
		t.Fatalf("レート制限を送り直せる失敗にしていません: %+v", b.Items)
	}
}

// アクセストークンの期限が切れたら、リフレッシュして送り直し、新しいトークンを保存する。
func TestAccessTokenRefreshedOnExpiry(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"))
	mock := mockapi.New()
	defer mock.Close()
	c := connect(t, e, mock, ProviderFreeeHR)
	if err := e.svc.SaveEmployeeMaps(ctx, c.ID, []EmployeeMap{{EmployeeID: 1, RemoteID: "9001"}}, e.actor()); err != nil {
		t.Fatal(err)
	}
	first := mock.AccessToken()

	// 期限が切れたことにして、こちらの控えも使えなくする
	if _, err := e.db.Write().ExecContext(ctx,
		`UPDATE integration_connection SET access_expires_at = '2020-01-01T00:00:00Z' WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	in := SendInput{ConnectionID: c.ID, Kind: "payroll", Period: "2026-08"}
	pv, _ := e.svc.PreviewSend(ctx, rbac.Visibility{All: true}, in)
	in.IdempotencyKey = pv.IdempotencyKey
	b, err := e.svc.Send(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != "done" {
		t.Fatalf("トークンを取り直して送れていません: %+v", b)
	}
	if mock.AccessToken() == first {
		t.Error("トークンを取り直していません")
	}
	// freee と同じく、使ったリフレッシュトークンは相手側で失効する
	if !mock.Revoked("refresh-1") {
		t.Error("まねたサーバーが、使ったリフレッシュトークンを失効させていません")
	}
}

// 連携の解除: 相手にトークンを失効させ、こちらからも消す。
func TestDisconnectRevokesTokens(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mock := mockapi.New()
	defer mock.Close()
	c := connect(t, e, mock, ProviderFreeeHR)
	token := mock.AccessToken()

	if err := e.svc.Disconnect(ctx, c.ID, "使わなくなったため", e.actor()); err != nil {
		t.Fatal(err)
	}
	if !mock.Revoked(token) {
		t.Error("相手にトークンを失効させていません")
	}
	after, err := e.svc.ConnectionByID(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "revoked" || after.HasAccessToken || after.HasRefreshToken {
		t.Errorf("こちらのトークンが残っています: %+v", after)
	}
	// 解除には理由が要る
	if err := e.svc.Disconnect(ctx, c.ID, "  ", e.actor()); err == nil {
		t.Error("理由なしで解除できました")
	}
	// 解除したあとは送れない
	in := SendInput{ConnectionID: c.ID, Kind: "payroll", Period: "2026-08"}
	if _, err := e.svc.Send(ctx, rbac.Visibility{All: true}, in, e.actor()); !biz.IsCode(err, "integration_not_connected") {
		t.Errorf("解除したあとに送れました: %v", err)
	}
}

// 見える範囲（役割の範囲）は、そのまま勤怠の読み取りへ渡す（部署の外の人を出さない）。
func TestSendPassesVisibilityThrough(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"))
	capture := &visCapture{export: e.src.export}
	e.svc.att = capture
	mock := mockapi.New()
	defer mock.Close()
	c := connect(t, e, mock, ProviderFreeeHR)

	want := rbac.Visibility{DepartmentIDs: []int64{7}}
	if _, err := e.svc.PreviewSend(ctx, want, SendInput{ConnectionID: c.ID, Kind: "payroll", Period: "2026-08"}); err != nil {
		t.Fatal(err)
	}
	if len(capture.last.DepartmentIDs) != 1 || capture.last.DepartmentIDs[0] != 7 {
		t.Errorf("見える範囲を渡していません: %+v", capture.last)
	}
	if capture.last.All {
		t.Error("見える範囲を「全社」に広げています")
	}
}

type visCapture struct {
	export *attendance.PayrollExport
	last   rbac.Visibility
}

func (v *visCapture) PayrollMonths(_ context.Context, vis rbac.Visibility, _ string, _ []int64) (*attendance.PayrollExport, error) {
	v.last = vis
	return v.export, nil
}
