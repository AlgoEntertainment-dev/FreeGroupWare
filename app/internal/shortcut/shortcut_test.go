package shortcut_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/shortcut"
)

// 置ける画面の一覧の定義の誤り（鍵の重なり・未定義の権限や機能・行き先の形）を見つける。
func TestCatalogIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	paths := map[string]bool{}
	for _, sc := range shortcut.Catalog {
		if sc.Key == "" || len(sc.Key) > 64 || strings.ContainsAny(sc.Key, " /") {
			t.Errorf("鍵の形が正しくありません: %q", sc.Key)
		}
		if seen[sc.Key] {
			t.Errorf("鍵が重なっています: %s", sc.Key)
		}
		seen[sc.Key] = true
		if !strings.HasPrefix(sc.Path, "/") || strings.HasPrefix(sc.Path, "//") || sc.Path == "/" {
			t.Errorf("%s: 行き先の形が正しくありません: %q", sc.Key, sc.Path)
		}
		if paths[sc.Path] {
			t.Errorf("%s: 行き先が重なっています: %s", sc.Key, sc.Path)
		}
		paths[sc.Path] = true
		if sc.Label == "" || sc.Icon == "" || sc.Group == "" {
			t.Errorf("%s: 名前・絵・分類のどれかがありません", sc.Key)
		}
		if sc.Permission == "" || !rbac.IsKnownPermission(sc.Permission) {
			t.Errorf("%s: 未定義の権限です: %q", sc.Key, sc.Permission)
		}
		if sc.Module != "" {
			if _, ok := modules.Get(sc.Module); !ok {
				t.Errorf("%s: 未定義の機能です: %q", sc.Key, sc.Module)
			}
		}
		if got, ok := shortcut.Lookup(sc.Key); !ok || got.Path != sc.Path {
			t.Errorf("%s: Lookup で引けません", sc.Key)
		}
	}
	if len(shortcut.Catalog) < shortcut.MaxPinned {
		t.Errorf("置ける画面の数（%d）が、置ける上限（%d）より少なくなっています", len(shortcut.Catalog), shortcut.MaxPinned)
	}
}

// 権限の無い人・使っていない機能の画面は開けない（理由つき）。一覧に無い鍵は置けない。
func TestReasonAndValidateWithoutPermissions(t *testing.T) {
	nobody := &rbac.Principal{}
	quotes, _ := shortcut.Lookup("quotes")
	if r := shortcut.Reason(nobody, map[string]bool{modules.Quote: true}, quotes); !strings.Contains(r, "権限") {
		t.Errorf("権限の無い人の理由: %q", r)
	}
	if r := shortcut.Reason(nobody, map[string]bool{}, quotes); !strings.Contains(r, "見積管理") {
		t.Errorf("使っていない機能の理由: %q", r)
	}
	if err := shortcut.Validate([]string{"no_such_screen"}, nil, nobody, nil); err == nil {
		t.Error("一覧に無い画面を置けました")
	}
	// すでに置いてある画面は、開けなくなっていても置いたままにできる
	if err := shortcut.Validate([]string{"quotes"}, []string{"quotes"}, nobody, nil); err != nil {
		t.Errorf("置いてあった画面を置いたままにできません: %v", err)
	}
	if err := shortcut.Validate([]string{"quotes"}, nil, nobody, nil); err == nil {
		t.Error("開けない画面を新しく置けました")
	}
	// 開けない画面は、名前も送らない（数だけ）。一覧に無い鍵・重なった鍵は数えない
	v := shortcut.BuildView([]string{"quotes", "no_such_screen", "quotes"}, nobody, map[string]bool{})
	if len(v.Items) != 0 || v.Hidden != 1 || len(v.Catalog) != 0 || v.Max != shortcut.MaxPinned {
		t.Errorf("開けない人の表示: %+v", v)
	}
}

// 画面からの保存では、いま開けないため名前を送っていない画面を消さずに残す（開けるようになると、また出る）
func TestKeepHiddenKeepsScreensTheUserCannotOpenNow(t *testing.T) {
	nobody := &rbac.Principal{}
	got := shortcut.KeepHidden([]string{"home_x"}, []string{"quotes", "home_x", "no_such_screen"}, nobody, map[string]bool{})
	if len(got) != 2 || got[0] != "home_x" || got[1] != "quotes" {
		t.Errorf("開けない画面が残っていません: %v", got)
	}
	full := make([]string, shortcut.MaxPinned)
	for i := range full {
		full[i] = "home_x"
	}
	if got := shortcut.KeepHidden(full, []string{"quotes"}, nobody, map[string]bool{}); len(got) != shortcut.MaxPinned {
		t.Errorf("置ける数を超えて残しました: %d 個", len(got))
	}
}
