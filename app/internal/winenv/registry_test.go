package winenv

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// 登録したもの（規則・タスク・利用者の Run）の名前を、アンインストールが読める形（UTF-8 の BOM つき・CRLF・1 行 1 つ）で記録する。
func TestRecordRegistrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Gyomu", RegistrationsFileName)
	RecordRegistrationsIn(path)
	t.Cleanup(func() { RecordRegistrationsIn("") })

	recordRegistration(RegFirewall, "試験の製品名")
	recordRegistration(RegFirewall, "試験の製品名") // 同じ行は足さない
	recordRegistration(RegTask, "試験の製品名")
	recordRegistration(RegRun, "S-1-5-21-1-2-3-1001", "新しい名前")
	recordRegistration(RegFirewall, "タブ\tを含む") // 記録しない
	recordRegistration(RegFirewall, `引用符"を含む`) // 記録しない
	recordRegistration(RegTask, "")            // 記録しない

	want := []string{"firewall\t試験の製品名", "task\t試験の製品名", "run\tS-1-5-21-1-2-3-1001\t新しい名前"}
	if got := ReadRegistrations(path); !reflect.DeepEqual(got, want) {
		t.Fatalf("記録: %q", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte("\xEF\xBB\xBF")) || !bytes.Contains(raw, []byte("\r\n")) {
		t.Errorf("形: %q", raw)
	}
	// 記録の場所が無ければ記録しない
	RecordRegistrationsIn("")
	recordRegistration(RegTask, "別の名前")
	if got := ReadRegistrations(path); len(got) != len(want) {
		t.Errorf("記録の場所が無いのに記録しました: %q", got)
	}
}
