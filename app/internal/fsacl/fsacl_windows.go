//go:build windows

package fsacl

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	maskFull   windows.ACCESS_MASK = 0x001F01FF // FILE_ALL_ACCESS
	maskModify windows.ACCESS_MASK = 0x001301BF // 読む・書く・実行・削除（権限の変更と所有者の変更はできない）
)

type windowsApplier struct{}

// Default は、この OS の読み書きの部品。
func Default() Applier { return windowsApplier{} }

func (windowsApplier) CurrentUserSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

func (windowsApplier) Apply(path string, entries []Entry) error {
	ea := make([]windows.EXPLICIT_ACCESS, 0, len(entries))
	for _, e := range entries {
		sid, err := windows.StringToSid(e.SID)
		if err != nil {
			return err
		}
		mask := maskModify
		if e.Access == AccessFull {
			mask = maskFull
		}
		ea = append(ea, windows.EXPLICIT_ACCESS{
			AccessPermissions: mask, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_UNKNOWN, TrusteeValue: windows.TrusteeValueFromSID(sid)},
		})
	}
	acl, err := windows.ACLFromEntries(ea, nil)
	if err != nil {
		return err
	}
	// 保護した DACL（親の権限を引き継がない）。下のフォルダ・ファイルは、この権限を引き継ぐ
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

func (windowsApplier) Read(path string) (ACL, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return ACL{}, err
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		return ACL{}, err
	}
	out := ACL{Protected: ctrl&windows.SE_DACL_PROTECTED != 0}
	dacl, _, err := sd.DACL()
	if err != nil {
		return out, err
	}
	if dacl == nil {
		// DACL が無い（NULL）のは、だれでもフル
		out.Entries = []Entry{{SID: SIDEveryone, Access: AccessFull}}
		return out, nil
	}
	for i := 0; i < int(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			return out, err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue // 拒否などは、許可の数に入れない
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		out.Entries = append(out.Entries, Entry{SID: sid.String(), Access: accessOf(ace.Mask), Inherited: ace.Header.AceFlags&windows.INHERITED_ACE != 0})
	}
	return out, nil
}

func accessOf(m windows.ACCESS_MASK) Access {
	switch {
	case m&windows.GENERIC_ALL != 0 || m&maskFull == maskFull:
		return AccessFull
	case m&maskModify == maskModify || (m&windows.GENERIC_WRITE != 0 && m&windows.DELETE != 0):
		return AccessModify
	}
	return AccessOther
}
