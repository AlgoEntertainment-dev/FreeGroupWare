package server

import (
	"context"

	"gyomu/app/internal/branding"
	"gyomu/app/internal/rbac"
)

// sessionCookieName はログインセッションの Cookie 名。
// 製品名ではなく技術識別子を使う。
const sessionCookieName = branding.SessionCookieName

type ctxKey int

const (
	ctxKeyPrincipal ctxKey = iota
	ctxKeySessionToken
)

func withPrincipal(ctx context.Context, p *rbac.Principal) context.Context {
	return context.WithValue(ctx, ctxKeyPrincipal, p)
}

// principalFrom はログイン中の利用者を返す。未ログインなら nil。
// canSeeLaborAmounts は、**社員 1 人ずつの労務費と単価を見てよいか**。
//
// 案件の原価と、勤怠と作業時間の突き合わせの両方で同じ決まりを使う。
// 別々に書くと、片方だけ直して食い違う（2026-09-26 の確認で、画面と口の両方を
// 確かめる必要があったところ）。
//
// **「単価を管理してよいか」とは別。**管理の可否は、同じ権限でも意味が違うので
// ここへまとめない（原価の設定の画面の can_manage）。
func canSeeLaborAmounts(ctx context.Context) bool {
	return principalFrom(ctx).Has(rbac.PermLaborRate)
}

func principalFrom(ctx context.Context) *rbac.Principal {
	if p, ok := ctx.Value(ctxKeyPrincipal).(*rbac.Principal); ok {
		return p
	}
	return nil
}

func withSessionToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, ctxKeySessionToken, token)
}

func sessionTokenFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeySessionToken).(string); ok {
		return v
	}
	return ""
}
