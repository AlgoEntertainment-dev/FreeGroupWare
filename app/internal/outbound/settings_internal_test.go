package outbound

// 設定の中の秘密（メールサーバーの合言葉）の扱いの試験。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 合言葉は封をして保存し、画面へ返さない。送るときだけ開いて使う。
func TestPasswordIsSealedAndNeverReturned(t *testing.T) {
	db := testfixture.NewDB(t)
	ctx := context.Background()
	now := timeutil.NowString()
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO app_user (id, login_id, display_name, password_hash, password_changed_at, created_at, updated_at)
        VALUES (1, 'u1', '管理者', 'x', ?, ?, ?)`, now, now, now); err != nil {
		t.Fatal(err)
	}
	s := NewService(db, nil)
	a := biz.Actor{UserID: 1, LoginID: "u1"}
	st, err := s.SaveSettings(ctx, SettingsInput{
		Mode: ModeSMTP, Host: "smtp.example.jp", Port: 587, Security: SecuritySTARTTLS,
		Username: "user", Password: "秘密の合言葉", FromAddress: "info@example.jp",
	}, a)
	if err != nil {
		t.Fatalf("設定を保存できません: %v", err)
	}
	if !st.HasPassword {
		t.Fatal("合言葉を保存できていません")
	}
	// 画面へ返す形（JSON）に合言葉が入らない
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "秘密の合言葉") {
		t.Errorf("画面へ返す設定に合言葉が入っています: %s", raw)
	}
	// DB にも平文では入らない
	var sealed string
	if err := db.Read().QueryRowContext(ctx, `SELECT password_sealed FROM outbound_setting WHERE id = 1`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if sealed == "" || strings.Contains(sealed, "秘密の合言葉") {
		t.Errorf("DB の合言葉: %q", sealed)
	}
	// 送るときは開いて使う
	tr, err := s.transportFor(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	smtp, ok := tr.(*SMTP)
	if !ok {
		t.Fatalf("送り方: %T", tr)
	}
	if smtp.Password != "秘密の合言葉" || smtp.Host != "smtp.example.jp" || smtp.Security != SecuritySTARTTLS {
		t.Errorf("送り方の中身: %+v", *smtp)
	}
	// 何も設定していなければ、送らない送り方になる
	if _, err := s.SaveSettings(ctx, SettingsInput{Mode: ModeNone}, a); err != nil {
		t.Fatal(err)
	}
	none, _ := s.Settings(ctx)
	tr2, err := s.transportFor(ctx, none)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tr2.(Disabled); !ok {
		t.Errorf("設定なしの送り方: %T", tr2)
	}
	if err := tr2.Send(ctx, Message{To: "a@example.jp", Subject: "件名", Body: "本文"}); err == nil {
		t.Error("設定していないのに送れました")
	}
}

// 暗号化しない送信は選べない（STARTTLS か TLS だけ）。
func TestSecurityMustBeEncrypted(t *testing.T) {
	cur := defaultSettings()
	for _, sec := range []string{"", "none", "plain"} {
		if _, err := applySettings(cur, SettingsInput{
			Mode: ModeSMTP, Host: "smtp.example.jp", Port: 587, Security: sec,
			FromAddress: "info@example.jp"}); err == nil {
			t.Errorf("暗号化しない設定を受け付けました: %q", sec)
		}
	}
	if _, err := applySettings(cur, SettingsInput{
		Mode: ModeSMTP, Host: "smtp.example.jp", Port: 465, Security: SecurityTLS,
		FromAddress: "info@example.jp"}); err != nil {
		t.Errorf("TLS の設定を受け付けません: %v", err)
	}
}
