package rbac

import "testing"

// すべての権限が、基本の権限・使う場面の無い権限・どれかの機能のどこか 1 か所に入っていること。
// 入れ忘れると、人ごとの設定では付けられない権限や、どの段階で付くか分からない権限ができる。
func TestEveryPermissionBelongsToAFeature(t *testing.T) {
	seen := map[string]int{}
	for _, p := range BasicPermissions {
		seen[p]++
	}
	for _, p := range UnusedPermissions {
		seen[p]++
	}
	for _, f := range Features {
		for _, p := range f.allPerms() {
			seen[p]++
		}
	}
	for _, def := range AllPermissions {
		if seen[def.Key] == 0 {
			t.Errorf("権限 %s が、どの機能にも入っていません", def.Key)
		}
	}
	for key, n := range seen {
		if !IsKnownPermission(key) {
			t.Errorf("機能の一覧に、定義の無い権限 %s があります", key)
		}
		// 予定を見る権限だけは、予定と会議室の 2 つに入る（会議室の空きを予定の権限で見るため）
		if n > 1 && key != PermScheduleRead {
			t.Errorf("権限 %s が %d か所に入っています", key, n)
		}
	}
}

func TestFeaturesHaveKnownGroupsAndUniqueKeys(t *testing.T) {
	groups := map[string]bool{}
	for _, g := range FeatureGroups {
		groups[g] = true
	}
	keys := map[string]bool{}
	for _, f := range Features {
		if !groups[f.Group] {
			t.Errorf("機能 %s の区分 %q が一覧にありません", f.Key, f.Group)
		}
		if keys[f.Key] {
			t.Errorf("機能の鍵 %s が重なっています", f.Key)
		}
		keys[f.Key] = true
		for _, need := range f.NeedsForWrite {
			if _, ok := FeatureByKey(need); !ok {
				t.Errorf("機能 %s の要る機能 %s がありません", f.Key, need)
			}
		}
	}
}

// 作成・変更を選んでも、承認・削除・確定・管理の強い操作は付かない
func TestWriteDoesNotGrantStrongOperations(t *testing.T) {
	levels := map[string]Level{}
	for _, f := range Features {
		switch {
		case f.Allows(LevelWrite):
			levels[f.Key] = LevelWrite
		case f.Allows(LevelRead):
			levels[f.Key] = LevelRead
		}
	}
	perms, _, err := ChoicePermissions(Choice{Levels: levels})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range Features {
		for _, s := range f.Strong {
			if _, ok := perms[s.Perm]; ok {
				t.Errorf("作成・変更だけで、強い操作 %s が付きました", s.Perm)
			}
		}
	}
	for _, p := range BasicPermissions {
		if _, ok := perms[p]; ok {
			t.Errorf("基本の権限 %s は選択からは付けない（役割から引き継ぐ）", p)
		}
	}
}

// 見積を作成・変更にすると、お客様の「閲覧」だけが足される（お客様の変更は足さない）
func TestQuoteWriteAddsCustomerReadOnly(t *testing.T) {
	perms, added, err := ChoicePermissions(Choice{Levels: map[string]Level{"quote": LevelWrite}})
	if err != nil {
		t.Fatal(err)
	}
	if perms[PermCustomerRead] != SourceRequired {
		t.Errorf("お客様の閲覧が足されていません: %v", perms)
	}
	for _, p := range []string{PermCustomerCreate, PermCustomerUpdate, PermCustomerDelete} {
		if _, ok := perms[p]; ok {
			t.Errorf("見積のために %s まで付きました", p)
		}
	}
	if len(added) != 1 || added[0].Feature != "customer" || added[0].Because != "quote" {
		t.Errorf("足したものの知らせが違います: %+v", added)
	}
	// すでにお客様を閲覧以上にしていれば、足したことにはしない
	perms, added, err = ChoicePermissions(Choice{Levels: map[string]Level{"quote": LevelWrite, "customer": LevelRead}})
	if err != nil {
		t.Fatal(err)
	}
	if perms[PermCustomerRead] != SourceChosen || len(added) != 0 {
		t.Errorf("選んだ閲覧を、足したものとして扱いました: %v %+v", perms, added)
	}
}

// 強い操作は、その機能を閲覧以上にしていないと選べない。段階の無い機能（承認）は選べる。選べない段階は断る
func TestChoiceValidation(t *testing.T) {
	if _, _, err := ChoicePermissions(Choice{Strong: []string{PermCustomerDelete}}); err == nil {
		t.Error("閲覧の無い機能の削除を選べてしまいました")
	}
	if _, _, err := ChoicePermissions(Choice{Strong: []string{PermApprovalApprove}}); err != nil {
		t.Errorf("承認を選べません: %v", err)
	}
	if _, _, err := ChoicePermissions(Choice{Levels: map[string]Level{"report": LevelWrite}}); err == nil {
		t.Error("売上集計で作成・変更を選べてしまいました")
	}
	if _, _, err := ChoicePermissions(Choice{Levels: map[string]Level{"nothing": LevelRead}}); err == nil {
		t.Error("無い機能を選べてしまいました")
	}
	if _, _, err := ChoicePermissions(Choice{Strong: []string{PermDashboardRead}}); err == nil {
		t.Error("基本の権限を強い操作として選べてしまいました")
	}
	// 部署は閲覧がだれにでも付くので、削除は段階を選ばなくても選べる
	if _, _, err := ChoicePermissions(Choice{Strong: []string{PermDepartmentDelete}}); err != nil {
		t.Errorf("部署の削除を選べません: %v", err)
	}
}

// 個別の設定の範囲は、役割の範囲より広くならない
func TestDeriveScopesNeverWidens(t *testing.T) {
	role := map[string]Scope{
		PermDashboardRead: ScopeAll, PermApprovalRead: ScopeSelf,
		PermExpenseRead: ScopeSelf, PermExpenseCreate: ScopeSelf,
		PermCustomerRead: ScopeDepartment, PermInvoiceRead: ScopeAll,
		PermAuditRead: ScopeAll, // 基本の権限ではないので、選ばなければ付かない（ユーザーとは別の機能）
	}
	chosen := map[string]Source{
		PermExpenseRead: SourceChosen, PermExpenseSettle: SourceChosen,
		PermCustomerRead: SourceChosen, PermCustomerUpdate: SourceChosen,
		PermSalesReport: SourceChosen,
		PermUserRead:    SourceChosen,
	}
	got := DeriveScopes(role, chosen)
	want := map[string]Scope{
		PermDashboardRead: ScopeAll, PermApprovalRead: ScopeSelf, // 基本の権限は役割のまま
		PermExpenseRead: ScopeSelf, PermExpenseSettle: ScopeSelf, // 経費は自分のみの役割 → 精算も自分のみ
		PermCustomerRead: ScopeDepartment, PermCustomerUpdate: ScopeDepartment, // 同じ機能の範囲
		PermSalesReport: ScopeAll,  // 販売のまとまりのいちばん広い範囲（請求を全社で見られる人）
		PermUserRead:    ScopeSelf, // 役割に無い機能は自分のみ
	}
	for p, s := range want {
		if got[p] != s {
			t.Errorf("%s の範囲が %q になりました（%q のはず）", p, got[p], s)
		}
	}
	if _, ok := got[PermAuditRead]; ok {
		t.Error("選んでいない権限が付きました")
	}
	// 役割が同じ機能（ユーザー）の変更を全社で持っていれば、閲覧を全社にしても範囲は広がらない
	same := DeriveScopes(map[string]Scope{PermUserUpdate: ScopeAll}, map[string]Source{PermUserRead: SourceChosen})
	if same[PermUserRead] != ScopeAll {
		t.Errorf("同じ機能の範囲を使っていません: %v", same)
	}
	if len(got) != len(want) {
		t.Errorf("権限の数が違います: %v", got)
	}
	for p, s := range got {
		if r, ok := role[p]; ok && s.rank() > r.rank() {
			t.Errorf("%s の範囲が役割（%s）より広い %s になりました", p, r, s)
		}
	}
}

// 役割の権限から読んだ段階・強い操作を、個別の設定のはじめの値にしたとき、役割に無い操作は増えない
func TestChoiceFromRoleStaysWithinRole(t *testing.T) {
	role := map[string]Scope{
		PermCustomerRead: ScopeAll, PermCustomerCreate: ScopeAll, PermCustomerUpdate: ScopeAll,
		PermQuoteRead: ScopeAll, PermInvoiceRead: ScopeAll, PermInvoiceIssue: ScopeAll,
		PermDepartmentRead: ScopeAll, PermCompanyRead: ScopeAll,
	}
	c := ChoiceFromPermissions(role)
	if c.Levels["customer"] != LevelWrite || c.Levels["quote"] != LevelRead || c.Levels["invoice"] != LevelRead {
		t.Errorf("段階の読み取りが違います: %+v", c.Levels)
	}
	if _, ok := c.Levels["department"]; ok {
		t.Error("閲覧だけの部署を選択に入れました（だれにでも付く閲覧）")
	}
	perms, _, err := ChoicePermissions(c)
	if err != nil {
		t.Fatal(err)
	}
	for p := range perms {
		if _, ok := role[p]; !ok {
			t.Errorf("役割に無い %s が増えました", p)
		}
	}
}
