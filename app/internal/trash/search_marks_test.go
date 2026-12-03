package trash_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/search"
	"gyomu/app/internal/trash"
)

// searchParents は、横断検索に「自分の種類」を持たない行（検索対象が △）について、実際にはどの
// 検索の種類の項目として索引に入っているかの対応。種類の鍵と、横断検索の種類の名前（search.Kind.Name）が
// 同じもの（○ の行のほとんど）は、ここに書かない（対応表が無くても自分の名前で見つかるため）。
// ここに書く分は、どれも Build 関数（app/internal/search/kinds_*.go）を読んで確かめたもの:
//   - customer_contact（お客様の担当者）: customer の「先方の担当者」の項目（kinds_sales.go buildCustomers）
//   - app_user（ログインユーザー）: 表示名（display_name）が、申請の「申請した人」（kinds_core.go buildApprovals）・
//     掲示板の「投稿した人」（kinds_people.go buildBoardPosts）・社内メールの「差出人」「宛先」（kinds_mail.go buildMail）に入る
//   - document_folder（共有資料のフォルダ）・document_category（資料の種類）・document_version（共有資料の版）:
//     document の「フォルダ」「資料の種類」「ファイル名」「版のメモ」の項目（kinds_library.go buildDocuments）
//   - link_category（リンクの分類）: link の「分類」の項目（kinds_library.go buildLinks）
//   - approval_action（承認の記録）: approval_request の「コメント」の項目（kinds_core.go buildApprovals）
var searchParents = map[string][]string{
	"customer_contact":  {"customer"},
	"app_user":          {"approval_request", "board_post", "mail_message"},
	"document_folder":   {"document"},
	"document_category": {"document"},
	"document_version":  {"document"},
	"link_category":     {"link"},
	"approval_action":   {"approval_request"},
}

// TestSearchMarksMatchRegistry は、削除の決まり（trash.Default）の「検索対象」（Doc.Search）が、横断検索
// （app/internal/search）に実際に登録されている種類と食い違っていないかを確かめる。
//
//   - ○ の行は、種類の鍵と同じ名前の横断検索の種類が無ければ誤り（検索できないのに ○ と書いている）。
//   - × の行、△ の行は、種類の鍵と同じ名前の横断検索の種類が「あれば」誤り（実は自分の種類を持っている＝○ に直す）。
//   - △ の行は、対応表（searchParents）に親の種類が無ければ誤り、親の種類が横断検索に無くても誤り
//     （書いた対応が古い・間違っている）。
//   - 横断検索の種類はすべて、削除の決まりに行が無ければ誤り（種類を足したら、この一覧にも行を足す）。
func TestSearchMarksMatchRegistry(t *testing.T) {
	kinds := search.Kinds()
	byName := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		byName[k.Name] = true
	}

	seen := make(map[string]bool, len(trash.Default().All()))
	for _, k := range trash.Default().All() {
		seen[k.Key] = true
		parents, mapped := searchParents[k.Key]
		own := byName[k.Key]
		mark := k.Doc.Search

		switch {
		case mark == "○":
			if mapped {
				t.Errorf("%s: 検索対象が「○」なのに、△ の対応表（searchParents）にも載っています（○ の行に対応表は要りません）", k.Key)
			}
			if !own {
				t.Errorf("%s: 検索対象が「○」ですが、横断検索に同じ名前（%s）の種類がありません", k.Key, k.Key)
			}
		case mark == "×":
			if mapped {
				t.Errorf("%s: 検索対象が「×」なのに、△ の対応表（searchParents）に載っています（△ に直し忘れていませんか）", k.Key)
			}
			if own {
				t.Errorf("%s: 検索対象が「×」ですが、横断検索に同じ名前（%s）の種類があります（○ に直してください）", k.Key, k.Key)
			}
		case strings.HasPrefix(mark, "△"):
			if !mapped || len(parents) == 0 {
				t.Errorf("%s: 検索対象が「△」ですが、△ の対応表（searchParents）に親の種類がありません", k.Key)
			}
			if own {
				t.Errorf("%s: 検索対象が「△」ですが、横断検索に同じ名前（%s）の種類もあります（○ に直してください）", k.Key, k.Key)
			}
			for _, p := range parents {
				if !byName[p] {
					t.Errorf("%s: △ の対応表にある親の種類 %q が、横断検索にありません（対応が古いか、名前が違います）", k.Key, p)
				}
			}
		default:
			t.Errorf("%s: 検索対象の印 %q が、○・×・△ のどれでもありません", k.Key, mark)
		}
	}

	for _, k := range kinds {
		if !seen[k.Name] {
			t.Errorf("横断検索の種類 %s（%s）に対応する行が、削除の決まり（data-inventory.md）にありません", k.Name, k.Label)
		}
	}
}
