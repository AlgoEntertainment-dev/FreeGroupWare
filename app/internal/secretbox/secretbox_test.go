package secretbox

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestSealAndOpen(t *testing.T) {
	secret := []byte("credential-Zx9_テスト-0123456789")
	sealed, err := Seal(secret)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, string(secret)) {
		t.Fatal("保存用の文字列に秘密がそのまま入っています")
	}
	if runtime.GOOS == "windows" && !strings.HasPrefix(sealed, "dpapi:") {
		t.Fatalf("Windows では DPAPI で暗号化するはず: %q", sealed[:10])
	}
	got, err := Open(sealed)
	if err != nil || string(got) != string(secret) {
		t.Fatalf("戻した秘密が違います: %q %v", got, err)
	}
	// 暗号化のたびに違う値になる（同じ秘密でも保存値から推測できない）
	if runtime.GOOS == "windows" {
		again, _ := Seal(secret)
		if again == sealed {
			t.Error("同じ秘密が同じ保存値になりました")
		}
	}
}

func TestOpenRejectsBrokenValues(t *testing.T) {
	sealed, err := Seal([]byte("abc"))
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{
		"空":          "",
		"形式の違う値":     "xyz:abcd",
		"符号化の壊れた値":   sealed[:len(sealed)-3] + "!!!",
		"中身の書き換え":    sealed[:len(sealed)-6] + "AAAAAA",
		"別の PC の値の例": "dpapi:AQAAANCMnd8BFdERjHoAwE/Cl+sBAAAA",
	} {
		if runtime.GOOS != "windows" && name == "中身の書き換え" {
			continue // 符号化だけの実装では書き換えを見分けられない
		}
		if _, err := Open(v); !errors.Is(err, ErrCannotOpen) {
			t.Errorf("%s を戻せてしまいました: %v", name, err)
		}
	}
	if _, err := Seal(nil); err == nil {
		t.Error("空の秘密を保存できてしまいました")
	}
}
