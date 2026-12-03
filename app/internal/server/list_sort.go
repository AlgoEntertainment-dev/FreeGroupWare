package server

import (
	"errors"
	"net/http"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/listsort"
)

// ---------------------------------------------------------------------------
// 一覧の並べ替え（見出しを押して並べ替える。open-issues P1-9）
//
// 並べ替えの指定は sort=<項目>&order=asc|desc。項目は一覧ごとの許可リスト（listsort.Table）にあるものだけ。
// 一覧の API と出力（CSV / Excel）で同じ条件を読む関数から呼ぶため、出力も画面と同じ並び順になる。
// ---------------------------------------------------------------------------

// listSort は一覧の並べ替えの指定（sort・order）を読み、一覧ごとの許可リストで確かめる。
//
// 指定が無ければゼロ値（いつもの並び順）。許可リストに無い項目・asc / desc 以外の向きは 422
// （黙って無視すると、画面の並び順と出力の並び順が食い違って見えるため）。
func listSort(r *http.Request, t listsort.Table) (listsort.Spec, error) {
	q := r.URL.Query()
	spec, err := listsort.Parse(q.Get("sort"), q.Get("order"), t)
	if err == nil {
		return spec, nil
	}
	field, msg := "sort", "この一覧は、指定された項目では並べ替えられません。"
	if errors.Is(err, listsort.ErrBadOrder) {
		field, msg = "order", "並べ替えの向きの指定が正しくありません（asc か desc で指定します）。"
	}
	e := httpx.UnprocessableEntity(msg).WithField(field, msg)
	e.Remedy = "一覧の見出しを押して、並べ替え直してください。"
	return listsort.Spec{}, e
}

// employeeSort は社員名簿の並べ替えに使える項目。指定が無いときは、これまでどおり社員番号の順。
var employeeSort = listsort.NewTable("e.id", "e.employee_no", map[string]listsort.Column{
	"employee_no": listsort.Col("e.employee_no"),
	// 氏名はフリガナの順（フリガナが無い人は名前）
	"name": listsort.Col(listsort.Either("e.last_name_kana || e.first_name_kana", "e.last_name || e.first_name")),
	// 部署は部署の並び順（部署の無い人は最後）
	"department": listsort.Col("d.sort_order", "d.name").BlankLast(),
	"position":   listsort.Col("e.position").BlankLast(),
	"hired_on":   listsort.Col("e.hired_on").BlankLast(),
})
