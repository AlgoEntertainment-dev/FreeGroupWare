package server

import "gyomu/app/internal/listsort"

// ---------------------------------------------------------------------------
// 一覧の並べ替え（open-issues P1-9）: 管理の画面の一覧
//
// 申請・承認・操作履歴・お知らせの並べ替えの許可リストは、それぞれの package（approval / audit / notify）に置く。
// ここには、この package の SQL で読む一覧（ユーザー）の許可リストを置く。
// ---------------------------------------------------------------------------

// userSort はユーザーの一覧の並べ替えに使える項目。指定が無いときは、これまでどおりログイン ID の順。
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。同じ値が並んだときは ID で並べる。
var userSort = listsort.NewTable("u.id", "u.login_id", map[string]listsort.Column{
	"login_id":     listsort.Col("u.login_id"),
	"display_name": listsort.Col("u.display_name"),
	// 社員はフリガナの順（社員とひも付いていない人は最後）
	"employee": listsort.Col(listsort.Either("e.last_name_kana || e.first_name_kana", "e.last_name || e.first_name")).BlankLast(),
	// 状態は 有効 → 無効 の順
	"status": listsort.Col("CASE WHEN u.is_active = 1 THEN 0 ELSE 1 END"),
	// 最後にログインした日時（まだログインしていない人は最後）
	"last_login_at": listsort.Col("u.last_login_at").BlankLast(),
})
