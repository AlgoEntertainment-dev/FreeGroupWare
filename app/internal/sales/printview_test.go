package sales

import (
	"encoding/json"
	"strings"
	"testing"

	"gyomu/app/internal/printdoc"
)

// 画面に返す帳票の中身は、項目が 1 つも無くても null にしない（必ず空の並び）。
//
// 2026-09-16 の実ブラウザの確かめで、特記事項（振込先など）の無いふつうの見積・納品・請求書の
// 詳細画面が「Cannot read properties of null (reading 'map')」で真っ白になった。
// Go の nil の並びが JSON で null になり、画面の .map() が落ちていた。
// 画面側にも守りを入れたが、API の側でも null を返さないようにする。
func TestPrintViewNeverReturnsNullLists(t *testing.T) {
	// 何も足していない帳票（特記事項なし・明細なし・税率の行なし）
	v := newPrintView(&printdoc.Document{Title: "御見積書", Number: "Q-0001"})

	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, key := range []string{"fields", "lines", "tax_rows", "extra", "totals"} {
		if strings.Contains(body, `"`+key+`":null`) {
			t.Errorf("%s が null です（空の並び [] のはず）: %s", key, body)
		}
		if !strings.Contains(body, `"`+key+`":[`) {
			t.Errorf("%s が並びとして出ていません: %s", key, body)
		}
	}
}

// 項目があるときは、そのまま出る（上の直しで中身を消していないこと）。
func TestPrintViewKeepsItsContent(t *testing.T) {
	v := newPrintView(&printdoc.Document{
		Title:  "御請求書",
		Number: "I-0001",
		Fields: []printdoc.Field{{Label: "請求番号", Value: "I-0001"}},
		Extra:  []printdoc.Field{{Label: "お振込先", Value: "サンプル銀行"}},
		Lines:  []printdoc.Line{{Item: "工事一式", Quantity: "1", Unit: "式", UnitPrice: 1000, Amount: 1000}},
	})
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"お振込先", "サンプル銀行", "工事一式", "I-0001"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%q が消えています: %s", want, raw)
		}
	}
}
