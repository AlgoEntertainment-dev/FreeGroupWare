package server_test

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"testing"
)

// 同じ添付先に、同じ名前・同じ中身のファイルは 1 つだけ登録できる。
// 通信が不安定なとき、遅れて届いた登録（保存できた）のあとに、届いていないと思って同じファイルを選び直すと、
// 送信の識別子は新しくなっているため、識別子だけでは二重の登録を止められなかった（全体の不安定な回線の試験で発見）。
func TestSameFileIsNotAttachedTwice(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	empID := h.enableEmployees(t)
	content := []byte("見積の控えです。")
	count := func() int {
		t.Helper()
		var list struct {
			Total int `json:"total"`
		}
		admin.do("GET", fmt.Sprintf("/api/attachments?owner_type=employee&owner_id=%d", empID), nil).decode(t, &list)
		return list.Total
	}

	first := createdID(t, admin.upload("employee", empID, "控え.txt", content), "1 件目の添付")

	// 同じ名前・同じ中身は断る（409。画面は「一覧をご確認ください」と案内する）
	res := admin.upload("employee", empID, "控え.txt", content)
	if res.status != http.StatusConflict || errorCode(t, res) != "attachment_duplicate" {
		t.Fatalf("同じファイルを二重に登録できました: %d %s", res.status, res.errorMessage())
	}
	if n := count(); n != 1 {
		t.Fatalf("二重の登録を断ったあとの件数: %d", n)
	}

	// 同じ送信の押し直し（同じ識別子）は、これまでどおり前に登録したものを返す（断らない）
	key := "dup-test-key-0001"
	again := uploadWithKey(t, admin, "employee", empID, "直した控え.txt", []byte("中身を直しました。"), key)
	if again.status != http.StatusCreated {
		t.Fatalf("別のファイルを登録できません: %d %s", again.status, again.errorMessage())
	}
	if replay := uploadWithKey(t, admin, "employee", empID, "直した控え.txt", []byte("中身を直しました。"), key); replay.status != http.StatusCreated {
		t.Fatalf("押し直しが断られました: %d %s", replay.status, replay.errorMessage())
	}

	// 名前が同じでも中身が違う（直した版）・中身が同じでも名前が違うものは登録できる
	createdID(t, admin.upload("employee", empID, "控え.txt", []byte("直した版です。")), "中身を直した版")
	createdID(t, admin.upload("employee", empID, "控えの写し.txt", content), "名前の違う写し")
	if n := count(); n != 4 {
		t.Fatalf("登録できるはずのファイルの件数: %d（4 のはず）", n)
	}

	// 消した（一覧に出ない）ものは数えない。同じファイルをもう一度付けられる
	if res := admin.do("DELETE", fmt.Sprintf("/api/attachments/%d", first), nil); res.status != http.StatusOK {
		t.Fatalf("添付を消せません: %d %s", res.status, res.errorMessage())
	}
	createdID(t, admin.upload("employee", empID, "控え.txt", content), "消したあとに付け直した添付")
}

// uploadWithKey は、送信の識別子（request_key）を付けてファイルを送る（画面と同じ送り方）。
func uploadWithKey(t *testing.T, c *client, ownerType string, ownerID int64, fileName string, content []byte, key string) response {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("owner_type", ownerType)
	_ = mw.WriteField("owner_id", fmt.Sprintf("%d", ownerID))
	_ = mw.WriteField("request_key", key)
	part, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", c.ts.URL+"/api/attachments", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: raw}
}
