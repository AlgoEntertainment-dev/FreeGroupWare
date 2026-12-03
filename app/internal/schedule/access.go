package schedule

// 予定を見る人ごとの見え方と、できること。
//
//   - 非公開の予定の中身が見えるのは、持ち主・作った人・参加者・代理（非公開の中身も任された人）だけ。
//     個人の予定は、予定を管理する人（schedule.event:manage）にも「予定あり」とだけ見せ、変更・取り消しもさせない（§2）。
//     部署・全社の予定と、非公開でない予定の管理は、これまでどおり
//   - 個人の予定を変える・取り消せるのは、持ち主（持ち主の決まっていない予定は作った人）・任された代理（段階のとおり）・
//     予定を管理する人（非公開の予定を除く）。代理でも、中身の見えない予定は変えられない
//   - 部署・全社の予定を変える・取り消せるのは、作った人と管理する人（これまでどおり）

import (
	"fmt"

	"gyomu/app/internal/biz"
)

// 権限が無い・任されていないときの種類（HTTP では 403）。
const (
	CodeNotEditable  = "not_editable"
	CodeNotDelegated = "not_delegated"
)

// AccessError は、見る人に権限が無い・任されていない操作（HTTP では 403）。種類は biz.IsCode で判定できる。
type AccessError struct {
	*biz.StateError
}

// Unwrap は中の StateError を返す。
func (e *AccessError) Unwrap() error { return e.StateError }

func denied(code, message, remedy string) error {
	return &AccessError{StateError: biz.State(code, message, remedy)}
}

// isOwner は、見る人が予定の持ち主（本人の個人の予定）かを返す。
func (v Viewer) isOwner(e *Event) bool {
	return v.EmployeeID != nil && e.OwnerEmployeeID != nil && *e.OwnerEmployeeID == *v.EmployeeID
}

// grantFor は、予定 e が見る人に任されている人の個人の予定なら、その代理を返す（本人の予定・部署や全社の予定は無し）。
func (v Viewer) grantFor(e *Event) (Grant, bool) {
	if e.Scope != ScopePersonal || e.OwnerEmployeeID == nil || v.isOwner(e) {
		return Grant{}, false
	}
	g, ok := v.Delegated[*e.OwnerEmployeeID]
	return g, ok
}

// MayCreateFor は、ownerEmployeeID の人の個人の予定を入れられるかを返す（本人・予定を管理する人・「作る・変える」以上で任された代理）。
func (v Viewer) MayCreateFor(ownerEmployeeID int64) bool {
	if v.EmployeeID != nil && *v.EmployeeID == ownerEmployeeID {
		return true
	}
	if v.Manager {
		return true
	}
	g, ok := v.Delegated[ownerEmployeeID]
	return ok && g.Create
}

// finish は見る人に合わせて、非公開の予定の中身を隠し、変更・取り消しができるかを決める。
func (v Viewer) finish(e *Event) {
	mine := v.isOwner(e)
	creator := e.CreatedByID == v.UserID
	attendee := false
	if v.EmployeeID != nil {
		for _, a := range e.Attendees {
			if a.ID == *v.EmployeeID {
				attendee = true
			}
		}
	}
	personal := e.Scope == ScopePersonal
	g, delegated := v.grantFor(e)
	see := !e.IsPrivate || mine || creator || attendee || (delegated && g.IncludePrivate) || (!personal && v.Manager)
	e.ViaDelegation = false
	switch {
	case !personal:
		e.CanEdit = v.Manager || creator
		e.CanDelete = e.CanEdit
	case mine || (e.OwnerEmployeeID == nil && creator):
		e.CanEdit, e.CanDelete = true, true
	default:
		manage := v.Manager && !e.IsPrivate
		byGrant := delegated && see
		e.CanEdit = manage || (byGrant && g.Create)
		e.CanDelete = manage || (byGrant && g.Delete)
		e.ViaDelegation = !manage && byGrant && g.Create
	}
	if !see {
		e.Masked = true
		e.Title = "予定あり"
		e.Location, e.Note = "", ""
		e.Attendees = []Person{}
	}
}

// deniedEdit は、変えられない予定を変えようとしたときのエラー（理由に合わせた説明）。e は finish の後のもの。
func (v Viewer) deniedEdit(e *Event) error {
	if g, ok := v.grantFor(e); ok {
		switch {
		case e.Masked:
			return denied(CodeNotEditable, fmt.Sprintf("%sさんの非公開の予定は、中身を任されていないため変えられません。", g.OwnerName),
				"非公開の予定も任せてもらうか、持ち主に変えてもらってください。")
		case !g.Create:
			return denied(CodeNotEditable, fmt.Sprintf("%sさんの予定は「%s」で任されているため、変えられません。", g.OwnerName, LevelLabel(g.Level)),
				"変えるには、「作る・変える」以上で任せてもらってください。")
		}
	}
	if e.Scope == ScopePersonal && e.IsPrivate {
		return denied(CodeNotEditable, "ほかの人の非公開の予定は変えられません（予定を管理する人も変えられません）。", "持ち主に連絡してください。")
	}
	return denied(CodeNotEditable, "この予定は、持ち主・作った人・予定を任された人・管理する人だけが変更できます。", "持ち主か作った人に連絡してください。")
}

// deniedDelete は、取り消せない予定を取り消そうとしたときのエラー。e は finish の後のもの。
func (v Viewer) deniedDelete(e *Event) error {
	if g, ok := v.grantFor(e); ok && !e.Masked && g.Create && !g.Delete {
		return denied(CodeNotEditable, fmt.Sprintf("%sさんの予定は「%s」で任されているため、取り消せません。", g.OwnerName, LevelLabel(g.Level)),
			"取り消すには、「作る・変える・消す」で任せてもらってください。")
	}
	if g, ok := v.grantFor(e); ok && (e.Masked || !g.Create) {
		return v.deniedEdit(e)
	}
	if e.Scope == ScopePersonal && e.IsPrivate {
		return denied(CodeNotEditable, "ほかの人の非公開の予定は取り消せません（予定を管理する人も取り消せません）。", "持ち主に連絡してください。")
	}
	return denied(CodeNotEditable, "この予定は、持ち主・作った人・予定を任された人・管理する人だけが取り消せます。", "持ち主か作った人に連絡してください。")
}

// checkOwner は、だれの予定として保存するかを確かめる。
//
//   - ほかの人の個人の予定を入れられるのは、予定を管理する人と、「作る・変える」以上で任された代理だけ
//   - 代理として変えるときは、持ち主と区分を変えられない（ほかの人の予定表へ移す・部署の予定にすることはできない）
func (v Viewer) checkOwner(cur *Event, in EventInput) error {
	if cur != nil && cur.ViaDelegation {
		if in.Scope != ScopePersonal || in.OwnerEmployeeID == nil || cur.OwnerEmployeeID == nil || *in.OwnerEmployeeID != *cur.OwnerEmployeeID {
			return denied(CodeNotDelegated, "代理では、予定の持ち主と区分は変えられません。", "持ち主に変えてもらってください。")
		}
		return nil
	}
	if in.Scope != ScopePersonal || in.OwnerEmployeeID == nil {
		return nil
	}
	owner := *in.OwnerEmployeeID
	if cur != nil && cur.OwnerEmployeeID != nil && *cur.OwnerEmployeeID == owner {
		return nil // 持ち主を変えない（変えられるかは finish で確かめた）
	}
	if v.MayCreateFor(owner) {
		return nil
	}
	if g, ok := v.Delegated[owner]; ok {
		return denied(CodeNotDelegated, fmt.Sprintf("%sさんの予定は「%s」で任されているため、入れられません。", g.OwnerName, LevelLabel(g.Level)),
			"予定を入れるには、「作る・変える」以上で任せてもらってください。")
	}
	return denied(CodeNotDelegated, "ほかの人の予定は入れられません（その人から予定を任されていません）。", "その人に予定の代理を頼んでください。")
}

// behalfText は、持ち主のほかの人が持ち主の予定を操作したときに操作履歴へ添える文（本人の予定なら空）。e は finish の後のもの。
func behalfText(v Viewer, e *Event) string {
	if e.Scope != ScopePersonal || e.OwnerEmployeeID == nil || v.isOwner(e) || e.OwnerName == "" {
		return ""
	}
	if e.ViaDelegation {
		return "（" + e.OwnerName + "さんの予定・代理）"
	}
	return "（" + e.OwnerName + "さんの予定）"
}

// auditName は、操作履歴に書く予定の呼び名（非公開の予定は件名を書かない。操作履歴を見る管理者にも件名を見せないため）。
func auditName(kind, title string, private bool) string {
	if private {
		return "非公開の" + kind
	}
	return kind + "「" + title + "」"
}
