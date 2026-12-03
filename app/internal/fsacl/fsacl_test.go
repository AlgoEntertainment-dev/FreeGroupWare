package fsacl

import (
	"errors"
	"reflect"
	"testing"
)

const (
	userA = "S-1-5-21-111-222-333-1001"
	userB = "S-1-5-21-111-222-333-1002"
)

// fakeApplier は、フォルダの権限を覚えておく偽物（本物の権限は変えない）。
type fakeApplier struct {
	acls     map[string]ACL
	applied  [][]Entry
	applyErr error
	// broken は、書いたのに読み直すと前のまま（直せなかったことを試す）
	broken bool
}

func (f *fakeApplier) CurrentUserSID() (string, error) { return userA, nil }
func (f *fakeApplier) Read(path string) (ACL, error) {
	a, ok := f.acls[path]
	if !ok {
		return ACL{}, errors.New("見つかりません")
	}
	return a, nil
}
func (f *fakeApplier) Apply(path string, entries []Entry) error {
	if f.applyErr != nil {
		return f.applyErr
	}
	f.applied = append(f.applied, entries)
	if !f.broken {
		f.acls[path] = ACL{Protected: true, Entries: entries}
	}
	return nil
}

// %ProgramData% の既定の権限（Users に読み取りと作成）を引き継いだフォルダ。
var inheritedFromProgramData = ACL{Entries: []Entry{
	{SID: SIDSystem, Access: AccessFull, Inherited: true},
	{SID: SIDAdministrators, Access: AccessFull, Inherited: true},
	{SID: "S-1-3-0", Access: AccessFull, Inherited: true},
	{SID: SIDUsers, Access: AccessOther, Inherited: true},
	{SID: SIDUsers, Access: AccessModify, Inherited: true},
}}

// 親の権限を引き継いだフォルダは、SYSTEM・Administrators はフル・この利用者は変更・Users は無し、に直す。直したら変えない。
func TestEnsurePrivateFixesInheritedFolder(t *testing.T) {
	f := &fakeApplier{acls: map[string]ACL{`C:\ProgramData\Gyomu`: inheritedFromProgramData}}
	if p := Problems(inheritedFromProgramData, userA); len(p) == 0 {
		t.Fatal("引き継いだ権限を問題なしと判断しました")
	}
	r, err := EnsurePrivate(f, `C:\ProgramData\Gyomu`)
	if err != nil || !r.Changed {
		t.Fatalf("直す: %+v %v", r, err)
	}
	want := []Entry{{SID: SIDSystem, Access: AccessFull}, {SID: SIDAdministrators, Access: AccessFull}, {SID: userA, Access: AccessModify}}
	if !reflect.DeepEqual(f.applied[0], want) {
		t.Errorf("与えた権限: %+v", f.applied[0])
	}
	r, err = EnsurePrivate(f, `C:\ProgramData\Gyomu`)
	if err != nil || r.Changed || len(f.applied) != 1 {
		t.Errorf("2 回目: %+v %v（変えないはず）", r, err)
	}
}

// 管理者が個別に足した利用者は残す。広い範囲の利用者（Everyone など）は残さない。
func TestEnsurePrivateKeepsIndividuallyGrantedUsers(t *testing.T) {
	acl := ACL{Protected: true, Entries: []Entry{
		{SID: SIDSystem, Access: AccessFull}, {SID: SIDAdministrators, Access: AccessFull},
		{SID: userA, Access: AccessModify}, {SID: userB, Access: AccessFull}, {SID: SIDEveryone, Access: AccessOther},
	}}
	f := &fakeApplier{acls: map[string]ACL{"D:\\data": acl}}
	if _, err := EnsurePrivate(f, "D:\\data"); err != nil {
		t.Fatal(err)
	}
	want := []Entry{{SID: SIDSystem, Access: AccessFull}, {SID: SIDAdministrators, Access: AccessFull}, {SID: userA, Access: AccessModify}, {SID: userB, Access: AccessModify}}
	if !reflect.DeepEqual(f.applied[0], want) {
		t.Errorf("与えた権限: %+v", f.applied[0])
	}
}

// 直せないとき・直したのに読み直すと問題が残るときは、誤りを返す（黙って進まない）。
func TestEnsurePrivateReportsFailures(t *testing.T) {
	f := &fakeApplier{acls: map[string]ACL{"x": inheritedFromProgramData}, applyErr: errors.New("アクセスが拒否されました")}
	if r, err := EnsurePrivate(f, "x"); err == nil || r.Changed || len(r.Problems) == 0 {
		t.Errorf("直せないとき: %+v %v", r, err)
	}
	f = &fakeApplier{acls: map[string]ACL{"x": inheritedFromProgramData}, broken: true}
	if r, err := EnsurePrivate(f, "x"); err == nil || len(r.Problems) == 0 {
		t.Errorf("読み直すと問題が残るとき: %+v %v", r, err)
	}
	if _, err := EnsurePrivate(f, "無いフォルダ"); err == nil {
		t.Error("読めないフォルダで進みました")
	}
}

func TestProblems(t *testing.T) {
	ok := ACL{Protected: true, Entries: []Entry{{SID: SIDSystem, Access: AccessFull}, {SID: SIDAdministrators, Access: AccessFull}, {SID: userA, Access: AccessModify}}}
	if p := Problems(ok, userA); len(p) != 0 {
		t.Errorf("あるべき権限: %v", p)
	}
	if p := Problems(ok, userB); len(p) != 1 {
		t.Errorf("別の利用者で動かすとき: %v", p)
	}
	for name, acl := range map[string]ACL{
		"引き継いでいる":           {Protected: false, Entries: ok.Entries},
		"Users に読み取り":       {Protected: true, Entries: append(append([]Entry{}, ok.Entries...), Entry{SID: SIDUsers, Access: AccessOther})},
		"SYSTEM が変更だけ":      {Protected: true, Entries: []Entry{{SID: SIDSystem, Access: AccessModify}, {SID: SIDAdministrators, Access: AccessFull}, {SID: userA, Access: AccessModify}}},
		"利用者が読むだけ":          {Protected: true, Entries: []Entry{{SID: SIDSystem, Access: AccessFull}, {SID: SIDAdministrators, Access: AccessFull}, {SID: userA, Access: AccessOther}}},
		"Administrators なし": {Protected: true, Entries: []Entry{{SID: SIDSystem, Access: AccessFull}, {SID: userA, Access: AccessModify}}},
	} {
		if p := Problems(acl, userA); len(p) == 0 {
			t.Errorf("%s: 問題なしと判断しました", name)
		}
	}
}
