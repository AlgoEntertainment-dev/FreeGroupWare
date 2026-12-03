// Package fsacl は、業務データと設定のフォルダの権限を、親の権限を引き継がないものにする。
//
//   - SYSTEM と Administrators はフル・アプリを動かす利用者（このプロセスの利用者）は変更
//   - Users・Authenticated Users・Everyone など、広い範囲の利用者には与えない
//     （親機にログオンできる別の利用者が、業務の DB・添付・バックアップ・この PC の範囲で封じた連携の資格情報を写せないように）
//   - 前から個別に許可してある利用者（管理者が足したもの）は、変更の権限まで残す
//   - 読む・書く部分（Applier）は差し替えられる（試験では偽物を使う）
package fsacl

import (
	"fmt"
	"strings"
)

// Access は、権限の強さ。
type Access string

// 権限の強さ。
const (
	AccessFull   Access = "full"   // フル（権限の変更・所有者の変更を含む）
	AccessModify Access = "modify" // 変更（読む・書く・実行・削除）
	AccessOther  Access = "other"  // 読むだけなど
)

// よく使う SID。
const (
	SIDSystem         = "S-1-5-18"
	SIDAdministrators = "S-1-5-32-544"
	SIDUsers          = "S-1-5-32-545"
	SIDEveryone       = "S-1-1-0"
)

// Entry は、許可の 1 行。
type Entry struct {
	SID    string
	Access Access
	// Inherited は、親のフォルダから引き継いだもの
	Inherited bool
}

// ACL は、フォルダの許可の一覧。Protected は、親の権限を引き継がないこと。
type ACL struct {
	Protected bool
	Entries   []Entry
}

// Applier は、フォルダの権限を読む・書く部品（Windows では windowsApplier。試験では差し替える）。
type Applier interface {
	CurrentUserSID() (string, error)
	Read(path string) (ACL, error)
	// Apply は、親の権限を引き継がない（保護した）権限にして、entries を、このフォルダ・下のフォルダ・ファイルに与える
	Apply(path string, entries []Entry) error
}

// isSpecificUser は、個別の利用者の SID か（ローカル・ドメインの利用者と、Microsoft Entra の利用者）。
func isSpecificUser(sid string) bool {
	return strings.HasPrefix(sid, "S-1-5-21-") || strings.HasPrefix(sid, "S-1-12-1-")
}

func stronger(a, b Access) Access {
	rank := map[Access]int{AccessOther: 1, AccessModify: 2, AccessFull: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// Problems は、acl が「業務データのフォルダの権限」になっていない理由を返す（空なら問題なし）。user はアプリを動かす利用者。
func Problems(acl ACL, user string) []string {
	var p []string
	if !acl.Protected {
		p = append(p, "親のフォルダの権限を引き継いでいます")
	}
	has := map[string]Access{}
	for _, e := range acl.Entries {
		if !isSpecificUser(e.SID) && e.SID != SIDSystem && e.SID != SIDAdministrators {
			p = append(p, fmt.Sprintf("広い範囲の利用者（%s）に権限があります", e.SID))
			continue
		}
		has[e.SID] = stronger(has[e.SID], e.Access)
	}
	if has[SIDSystem] != AccessFull {
		p = append(p, "SYSTEM にフルの権限がありません")
	}
	if has[SIDAdministrators] != AccessFull {
		p = append(p, "Administrators にフルの権限がありません")
	}
	if a := has[user]; a != AccessFull && a != AccessModify {
		p = append(p, "アプリを動かす利用者に、変更の権限がありません")
	}
	return p
}

// Desired は、あるべき権限（SYSTEM・Administrators はフル・この利用者は変更・前から個別に許可してある利用者は変更まで）。
func Desired(current ACL, user string) []Entry {
	out := []Entry{{SID: SIDSystem, Access: AccessFull}, {SID: SIDAdministrators, Access: AccessFull}}
	seen := map[string]bool{SIDSystem: true, SIDAdministrators: true}
	if !seen[user] {
		out = append(out, Entry{SID: user, Access: AccessModify})
		seen[user] = true
	}
	for _, e := range current.Entries {
		if isSpecificUser(e.SID) && !seen[e.SID] && !e.Inherited && (e.Access == AccessFull || e.Access == AccessModify) {
			seen[e.SID] = true
			out = append(out, Entry{SID: e.SID, Access: AccessModify})
		}
	}
	return out
}

// Result は、EnsurePrivate の結果。
type Result struct {
	Path    string
	Changed bool
	// Problems は、直せなかったときに残っている問題
	Problems []string
}

// EnsurePrivate は、フォルダの権限を確かめ、あるべき形でなければ直して、直したあとを読み直して確かめる。
func EnsurePrivate(a Applier, path string) (Result, error) {
	r := Result{Path: path}
	user, err := a.CurrentUserSID()
	if err != nil {
		return r, fmt.Errorf("アプリを動かす利用者を調べられません: %w", err)
	}
	cur, err := a.Read(path)
	if err != nil {
		return r, fmt.Errorf("フォルダ（%s）の権限を読めません: %w", path, err)
	}
	if len(Problems(cur, user)) == 0 {
		return r, nil
	}
	if err := a.Apply(path, Desired(cur, user)); err != nil {
		r.Problems = Problems(cur, user)
		return r, fmt.Errorf("フォルダ（%s）の権限を直せません（管理者が作ったフォルダなら、インストーラか管理者が直します）: %w", path, err)
	}
	r.Changed = true
	after, err := a.Read(path)
	if err != nil {
		return r, fmt.Errorf("直したあとのフォルダ（%s）の権限を読めません: %w", path, err)
	}
	if p := Problems(after, user); len(p) > 0 {
		r.Problems = p
		return r, fmt.Errorf("直したあとのフォルダ（%s）の権限に問題が残っています: %s", path, strings.Join(p, "・"))
	}
	return r, nil
}

// Secure は、この OS の部品で EnsurePrivate を行う（Windows のほかでは何もしない）。
func Secure(path string) (Result, error) {
	a := Default()
	if a == nil {
		return Result{Path: path}, nil
	}
	return EnsurePrivate(a, path)
}
