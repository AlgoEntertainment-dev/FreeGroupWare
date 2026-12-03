package server_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/server"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 社内メールの操作の性能と、同時の操作の正しさ。GYOMU_PERF=1 のときだけ動かす（ふだんの go test では飛ばす）。
//
//	GYOMU_PERF=1 GYOMU_PERF_MAIL_OUT=perf-mail.json go test ./internal/server/ -run TestMailOperationsPerformance -timeout 30m -v
//
// 利用者 501 人（ログインして操作する 50 人・全員宛ての宛先に数える 450 人・管理者）と、あらかじめ入れたメール 2 万通の会社で、
// 画面と同じ HTTP の API から測る。
//   - 50 人が同時に送る（1 人 2 通。宛先 3〜5 人）
//   - 500 人宛ての全員宛て送信（send_all）
//   - 20 人が同時に受信の一覧を開く
//   - 同じメールを、宛先の 10 人が同時に 3 回ずつ開く（初回既読日時は 1 人に 1 回だけ入り、あとで変わらない）
//   - 同じ下書きを 2 回同時に送る（ちょうど 1 回だけ成功）× 20 通
//   - バックアップを作っているあいだに送る（どちらも成功し、バックアップの DB の写しの社内メールがそろっている）
// ---------------------------------------------------------------------------

type mailOpStats struct {
	Count  int     `json:"count"`
	Errors int     `json:"errors"`
	WallMs float64 `json:"wall_ms"`
	P50Ms  float64 `json:"p50_ms"`
	P95Ms  float64 `json:"p95_ms"`
	MaxMs  float64 `json:"max_ms"`
}

func msOf(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func mailOpSummary(lat []time.Duration, errs int, wall time.Duration) mailOpStats {
	s := mailOpStats{Count: len(lat), Errors: errs, WallMs: msOf(wall)}
	if len(lat) == 0 {
		return s
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	s.P50Ms, s.P95Ms, s.MaxMs = msOf(lat[len(lat)/2]), msOf(lat[int(float64(len(lat)-1)*0.95)]), msOf(lat[len(lat)-1])
	return s
}

// perfDo は、同時の操作のための要求（試験を止めない。状態の番号と本文を返す。つながらなければ -1）。
func (c *client) perfDo(method, path string, payload any) (int, []byte) {
	var reader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return -1, nil
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.ts.URL+path, reader)
	if err != nil {
		return -1, nil
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return -1, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

// perfSendMail は、下書きを作って送る（試験を止めない）。送れたらメールの ID と、送る API だけの時間を返す。
func (c *client) perfSendMail(subject string, to []int64) (int64, time.Duration, bool) {
	st, body := c.perfDo("POST", "/api/mail/drafts", map[string]any{"subject": subject, "body": "社内メールの性能の確かめです。", "recipient_ids": to})
	if st != http.StatusCreated {
		return 0, 0, false
	}
	var d struct {
		ID      int64 `json:"id"`
		Version int64 `json:"version"`
	}
	if json.Unmarshal(body, &d) != nil {
		return 0, 0, false
	}
	t0 := time.Now()
	st, _ = c.perfDo("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version})
	return d.ID, time.Since(t0), st == http.StatusOK
}

// otherUsers は、users から except を除いて k 人を選ぶ。
func otherUsers(r *rand.Rand, users []int64, except int64, k int) []int64 {
	seen := map[int64]bool{except: true}
	var out []int64
	for len(out) < k {
		if u := users[r.Intn(len(users))]; !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

type mailPerfReport struct {
	GeneratedAt string `json:"generated_at"`
	Go          string `json:"go"`
	OS          string `json:"os"`
	CPUs        int    `json:"cpus"`
	Users       struct {
		LoggedIn int `json:"logged_in"`
		Total    int `json:"total"`
	} `json:"users"`
	Seed struct {
		Messages int     `json:"messages"`
		BoxRows  int     `json:"box_rows"`
		Seconds  float64 `json:"seconds"`
	} `json:"seed"`
	ConcurrentSend struct {
		Senders      int         `json:"senders"`
		PerSender    int         `json:"per_sender"`
		Messages     int         `json:"messages"`
		Send         mailOpStats `json:"send"`
		DraftAndSend mailOpStats `json:"draft_and_send"`
		Consistent   bool        `json:"consistent"`
	} `json:"concurrent_send_50"`
	AllSend struct {
		Recipients             int     `json:"recipients"`
		Ms                     float64 `json:"ms"`
		BoxRows                int     `json:"box_rows"`
		Notifications          int     `json:"notifications"`
		NotificationRecipients int     `json:"notification_recipients"`
	} `json:"all_send_500"`
	Inbox          mailOpStats `json:"concurrent_inbox_20"`
	ConcurrentOpen struct {
		Recipients    int         `json:"recipients"`
		OpensEach     int         `json:"opens_each"`
		Stats         mailOpStats `json:"stats"`
		AllRead       bool        `json:"all_read"`
		FirstReadOnce bool        `json:"first_read_once"`
	} `json:"concurrent_open"`
	DoubleSend struct {
		Trials       int         `json:"trials"`
		ExactlyOneOK int         `json:"exactly_one_ok"`
		Stats        mailOpStats `json:"stats"`
		Consistent   bool        `json:"consistent"`
	} `json:"double_send"`
	SendDuringBackup struct {
		BackupMs     float64     `json:"backup_ms"`
		BackupStatus int         `json:"backup_status"`
		Sends        mailOpStats `json:"sends"`
		SentBefore   int         `json:"sent_before"`
		SentInCopy   int         `json:"sent_in_copy"`
		SentAfter    int         `json:"sent_after"`
		IntegrityOK  bool        `json:"integrity_ok"`
		Consistent   bool        `json:"consistent"`
		CopyBytes    int64       `json:"copy_bytes"`
	} `json:"send_during_backup"`
	HeapMB float64 `json:"heap_mb"`
}

// extractBackupDB は、バックアップの書庫から DB の写しを取り出し、その場所を返す。
func extractBackupDB(t *testing.T, archive string) string {
	t.Helper()
	zr, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatalf("書庫を開けません: %v", err)
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if !strings.HasSuffix(f.Name, ".db") || strings.Contains(f.Name, "attachments") || strings.Contains(f.Name, "documents") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(t.TempDir(), "copy.db")
		out, err := os.Create(dst)
		if err != nil {
			t.Fatal(err)
		}
		_, cerr := io.Copy(out, rc)
		_ = rc.Close()
		if err := out.Close(); err != nil || cerr != nil {
			t.Fatalf("DB の写しを取り出せません: %v %v", err, cerr)
		}
		return dst
	}
	t.Fatal("書庫に DB の写しがありません")
	return ""
}

func TestMailOperationsPerformance(t *testing.T) {
	if os.Getenv("GYOMU_PERF") != "1" {
		t.Skip("性能の確かめは GYOMU_PERF=1 のときだけ動かします")
	}
	ctx := context.Background()
	var backupDir string
	h := newHarnessWith(t, func(o *server.Options) {
		backupDir = o.Config.Storage.BackupDir
		o.Backup = backup.NewManager(backup.Options{
			DB: o.DB, DataDir: o.Config.Storage.DataDir, DatabasePath: o.DB.Path(),
			AttachmentDir: filepath.Join(o.Config.Storage.DataDir, "data", "attachments"), MailAttachmentDir: o.Config.MailAttachmentDir(),
			BackupDir: backupDir, AppVersion: "test",
		})
	})
	h.setup()
	if _, err := modules.Enable(ctx, h.db, modules.Mail, true, nil); err != nil {
		t.Fatal(err)
	}
	rep := mailPerfReport{GeneratedAt: time.Now().UTC().Format(time.RFC3339), Go: runtime.Version(), OS: runtime.GOOS + "/" + runtime.GOARCH, CPUs: runtime.NumCPU()}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := h.db.Read().QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}

	// 利用者: ログインして操作する 50 人と、全員宛ての宛先に数える 450 人（ログインしない）。どちらも一般社員
	hash, err := auth.HashPassword(testfixture.TestPassword)
	if err != nil {
		t.Fatal(err)
	}
	now := timeutil.NowString()
	var users []int64
	if err := h.db.Tx(ctx, func(tx *sql.Tx) error {
		var roleID int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM role WHERE code = 'employee'`).Scan(&roleID); err != nil {
			return err
		}
		for i := 0; i < 500; i++ {
			login, name, pw := fmt.Sprintf("bulk%03d", i), fmt.Sprintf("社員%03d", i), "not-used"
			if i < 50 {
				login, name, pw = fmt.Sprintf("mp%02d", i), fmt.Sprintf("送る人%02d", i), hash
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO app_user (login_id, display_name, password_hash, password_changed_at, created_at, updated_at, is_active)
                VALUES (?, ?, ?, ?, ?, ?, 1)`, login, name, pw, now, now, now)
			if err != nil {
				return err
			}
			uid, _ := res.LastInsertId()
			if _, err := tx.ExecContext(ctx, `INSERT INTO user_role (user_id, role_id) VALUES (?, ?)`, uid, roleID); err != nil {
				return err
			}
			if i < 50 {
				users = append(users, uid)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	clients := make([]*client, len(users))
	for i := range users {
		clients[i] = h.login(fmt.Sprintf("mp%02d", i), testfixture.TestPassword)
	}
	rep.Users.LoggedIn, rep.Users.Total = len(users), count(`SELECT COUNT(*) FROM app_user`)

	// あらかじめ入れるメール 2 万通（50 人のあいだ。送信の API と同じ順で DB に入れる）
	seedStart := time.Now()
	r := rand.New(rand.NewSource(39))
	if err := h.db.Tx(ctx, func(tx *sql.Tx) error {
		stmt := func(q string) *sql.Stmt {
			st, err := tx.PrepareContext(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			return st
		}
		msg := stmt(`INSERT INTO mail_message (sender_id, status, kind, subject, body, created_at, updated_at) VALUES (?, 'draft', 'new', ?, ?, ?, ?)`)
		rcpt := stmt(`INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, ?)`)
		sent := stmt(`UPDATE mail_message SET status = 'sent', sent_at = ?, updated_at = ?, recipient_count = ? WHERE id = ?`)
		box := stmt(`INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread) VALUES (?, ?, ?, ?, ?)`)
		for _, st := range []*sql.Stmt{msg, rcpt, sent, box} {
			defer func() { _ = st.Close() }()
		}
		base := time.Now().Add(-400 * 24 * time.Hour)
		for i := 0; i < 20000; i++ {
			from := users[r.Intn(len(users))]
			to := otherUsers(r, users, from, 1+r.Intn(4))
			at := timeutil.Format(base.Add(time.Duration(i) * 20 * time.Minute))
			res, err := msg.ExecContext(ctx, from, fmt.Sprintf("定例の連絡 %05d", i), strings.Repeat("社内の連絡の本文です。", 20), at, at)
			if err != nil {
				return err
			}
			id, _ := res.LastInsertId()
			for j, u := range to {
				if _, err := rcpt.ExecContext(ctx, id, u, j); err != nil {
					return err
				}
			}
			if _, err := sent.ExecContext(ctx, at, at, len(to), id); err != nil {
				return err
			}
			if _, err := box.ExecContext(ctx, id, from, "sender", at, 0); err != nil {
				return err
			}
			for _, u := range to {
				unread := 0
				if r.Intn(100) < 20 {
					unread = 1
				}
				if _, err := box.ExecContext(ctx, id, u, "recipient", at, unread); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rep.Seed.Seconds = time.Since(seedStart).Seconds()
	rep.Seed.Messages, rep.Seed.BoxRows = count(`SELECT COUNT(*) FROM mail_message`), count(`SELECT COUNT(*) FROM mail_box`)

	// 1. 50 人が同時に送る（1 人 2 通。宛先 3〜5 人）
	{
		const perSender = 2
		var (
			mu            sync.Mutex
			sendLat, both []time.Duration
			errs          int
			wg            sync.WaitGroup
		)
		start := make(chan struct{})
		for i, c := range clients {
			wg.Add(1)
			go func(i int, c *client) {
				defer wg.Done()
				rr := rand.New(rand.NewSource(int64(1000 + i)))
				<-start
				for k := 0; k < perSender; k++ {
					t0 := time.Now()
					_, sendOnly, ok := c.perfSendMail(fmt.Sprintf("同時送信の試験 %02d-%d", i, k), otherUsers(rr, users, users[i], 3+rr.Intn(3)))
					total := time.Since(t0)
					mu.Lock()
					if ok {
						sendLat, both = append(sendLat, sendOnly), append(both, total)
					} else {
						errs++
					}
					mu.Unlock()
				}
			}(i, c)
		}
		t0 := time.Now()
		close(start)
		wg.Wait()
		wall := time.Since(t0)
		cs := &rep.ConcurrentSend
		cs.Senders, cs.PerSender = len(clients), perSender
		cs.Send, cs.DraftAndSend = mailOpSummary(sendLat, errs, wall), mailOpSummary(both, errs, wall)
		cs.Messages = count(`SELECT COUNT(*) FROM mail_message WHERE subject LIKE '同時送信の試験%' AND status = 'sent'`)
		bad := count(`SELECT COUNT(*) FROM mail_message m WHERE m.subject LIKE '同時送信の試験%' AND (m.status <> 'sent'
            OR (SELECT COUNT(*) FROM mail_box b WHERE b.message_id = m.id) <> m.recipient_count + 1
            OR (SELECT COUNT(*) FROM mail_recipient x WHERE x.message_id = m.id) <> m.recipient_count
            OR (SELECT COUNT(*) FROM notification n WHERE n.source_type = 'mail_message' AND n.source_id = m.id) <> 1)`)
		cs.Consistent = bad == 0 && cs.Messages == len(clients)*perSender && errs == 0
		if !cs.Consistent {
			t.Errorf("50 人の同時の送信: 送れた %d 通・失敗 %d・そろっていない %d 通", cs.Messages, errs, bad)
		}
	}

	// 2. 500 人宛ての全員宛て送信
	{
		var cnt struct {
			Count int `json:"count"`
		}
		admin.do("GET", "/api/mail/recipients?all=1", nil).decode(t, &cnt)
		res := admin.do("POST", "/api/mail/drafts", map[string]any{"subject": "全社のお知らせ（500 人）", "body": "全員へのお知らせです。", "to_all": true})
		mailExpect(t, res, http.StatusCreated, "全員宛ての下書き")
		var d mailDraftResp
		res.decode(t, &d)
		t0 := time.Now()
		res = admin.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version, "confirm_count": cnt.Count})
		rep.AllSend.Ms = msOf(time.Since(t0))
		mailExpect(t, res, http.StatusOK, "全員宛てに送る")
		rep.AllSend.Recipients = cnt.Count
		rep.AllSend.BoxRows = count(`SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND role = 'recipient'`, d.ID)
		rep.AllSend.Notifications = count(`SELECT COUNT(*) FROM notification WHERE source_type = 'mail_message' AND source_id = ?`, d.ID)
		rep.AllSend.NotificationRecipients = count(`SELECT COUNT(*) FROM notification_recipient nr JOIN notification n ON n.id = nr.notification_id
            WHERE n.source_type = 'mail_message' AND n.source_id = ?`, d.ID)
		if cnt.Count != 500 || rep.AllSend.BoxRows != 500 || rep.AllSend.Notifications != 1 || rep.AllSend.NotificationRecipients != 500 {
			t.Errorf("500 人宛ての全員宛て送信の結果: %+v", rep.AllSend)
		}
	}

	// 3. 20 人が同時に受信の一覧を開く（1 人 5 回）
	{
		var (
			mu   sync.Mutex
			lat  []time.Duration
			errs int
			wg   sync.WaitGroup
		)
		start := make(chan struct{})
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(c *client) {
				defer wg.Done()
				<-start
				for k := 0; k < 5; k++ {
					t0 := time.Now()
					st, _ := c.perfDo("GET", fmt.Sprintf("/api/mail/messages?folder=inbox&page=%d&per_page=30", 1+k%3), nil)
					d := time.Since(t0)
					mu.Lock()
					lat = append(lat, d)
					if st != http.StatusOK {
						errs++
					}
					mu.Unlock()
				}
			}(clients[i])
		}
		t0 := time.Now()
		close(start)
		wg.Wait()
		rep.Inbox = mailOpSummary(lat, errs, time.Since(t0))
		if errs > 0 {
			t.Errorf("同時の受信の一覧で %d 回うまくいきませんでした", errs)
		}
	}

	// 4. 同じメールを、宛先の 10 人が同時に 3 回ずつ開く（初回既読日時は 1 人に 1 回だけ）
	{
		const opens = 3
		id := clients[0].mailSendText(t, users[1:11], "同時に開く試験", "宛先の 10 人が同時に開きます。")
		var (
			mu   sync.Mutex
			lat  []time.Duration
			errs int
			wg   sync.WaitGroup
		)
		start := make(chan struct{})
		for i := 1; i <= 10; i++ {
			for k := 0; k < opens; k++ {
				wg.Add(1)
				go func(c *client) {
					defer wg.Done()
					<-start
					t0 := time.Now()
					st, _ := c.perfDo("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil)
					d := time.Since(t0)
					mu.Lock()
					lat = append(lat, d)
					if st != http.StatusOK {
						errs++
					}
					mu.Unlock()
				}(clients[i])
			}
		}
		t0 := time.Now()
		close(start)
		wg.Wait()
		co := &rep.ConcurrentOpen
		co.Recipients, co.OpensEach, co.Stats = 10, opens, mailOpSummary(lat, errs, time.Since(t0))
		readState := func() map[int64]string {
			rows, err := h.db.Read().QueryContext(ctx, `SELECT user_id, COALESCE(first_read_at, ''), is_unread FROM mail_box
                WHERE message_id = ? AND role = 'recipient'`, id)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			out := map[int64]string{}
			for rows.Next() {
				var uid int64
				var first string
				var unread int
				if err := rows.Scan(&uid, &first, &unread); err != nil {
					t.Fatal(err)
				}
				if unread == 1 {
					first = ""
				}
				out[uid] = first
			}
			return out
		}
		first := readState()
		co.AllRead = len(first) == 10
		for _, v := range first {
			co.AllRead = co.AllRead && v != ""
		}
		// もう一度開いても、初回既読日時は変わらない
		time.Sleep(5 * time.Millisecond)
		for i := 1; i <= 10; i++ {
			if st, _ := clients[i].perfDo("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil); st != http.StatusOK {
				errs++
			}
		}
		again := readState()
		co.FirstReadOnce = co.AllRead && errs == 0
		for uid, v := range first {
			co.FirstReadOnce = co.FirstReadOnce && again[uid] == v
		}
		if !co.AllRead || !co.FirstReadOnce {
			t.Errorf("同じメールを同時に開いた結果: %+v %v %v", co, first, again)
		}
	}

	// 5. 同じ下書きを 2 回同時に送る（ちょうど 1 回だけ成功）× 20 通
	{
		var (
			lat        []time.Duration
			mu         sync.Mutex
			exactlyOne int
			ids        []int64
		)
		t0 := time.Now()
		for i := 0; i < 20; i++ {
			d := clients[i].mailDraft(t, []int64{users[(i+1)%len(users)]}, fmt.Sprintf("二重送信の試験 %02d", i))
			ids = append(ids, d.ID)
			var st [2]int
			var wg sync.WaitGroup
			start := make(chan struct{})
			for k := 0; k < 2; k++ {
				wg.Add(1)
				go func(k int) {
					defer wg.Done()
					<-start
					t1 := time.Now()
					st[k] = clients[i].mailRawPost(fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version})
					dd := time.Since(t1)
					mu.Lock()
					lat = append(lat, dd)
					mu.Unlock()
				}(k)
			}
			close(start)
			wg.Wait()
			ok, conflict := 0, 0
			for _, s := range st {
				switch s {
				case http.StatusOK:
					ok++
				case http.StatusConflict:
					conflict++
				}
			}
			if ok == 1 && conflict == 1 {
				exactlyOne++
			} else {
				t.Errorf("同じ下書きを 2 回同時に送った結果: %v", st)
			}
		}
		ds := &rep.DoubleSend
		ds.Trials, ds.ExactlyOneOK, ds.Stats = 20, exactlyOne, mailOpSummary(lat, 0, time.Since(t0))
		bad := 0
		for _, id := range ids {
			if count(`SELECT COUNT(*) FROM mail_box WHERE message_id = ?`, id) != 2 ||
				count(`SELECT COUNT(*) FROM notification WHERE source_type = 'mail_message' AND source_id = ?`, id) != 1 {
				bad++
			}
		}
		ds.Consistent = bad == 0
		if bad > 0 {
			t.Errorf("二重送信の試験で、箱の行かお知らせが重なったメール: %d 通", bad)
		}
	}

	// 6. バックアップを作っているあいだに送る（どちらも成功し、バックアップの DB の写しの社内メールがそろっている）
	{
		sb := &rep.SendDuringBackup
		sb.SentBefore = count(`SELECT COUNT(*) FROM mail_message WHERE status = 'sent'`)
		var (
			mu   sync.Mutex
			lat  []time.Duration
			errs int
			wg   sync.WaitGroup
		)
		stop := make(chan struct{})
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func(i int, c *client) {
				defer wg.Done()
				for k := 0; k < 200; k++ {
					select {
					case <-stop:
						return
					default:
					}
					t0 := time.Now()
					_, _, ok := c.perfSendMail(fmt.Sprintf("バックアップ中の送信 %02d-%03d", i, k), []int64{users[(i+1)%len(users)], users[(i+2)%len(users)]})
					d := time.Since(t0)
					mu.Lock()
					lat = append(lat, d)
					if !ok {
						errs++
					}
					mu.Unlock()
				}
			}(i, clients[10+i])
		}
		time.Sleep(100 * time.Millisecond) // 送り始めてから、バックアップを始める
		t0 := time.Now()
		res := admin.do("POST", "/api/backups", map[string]any{"note": "社内メールを送っているあいだのバックアップ"})
		sb.BackupMs, sb.BackupStatus = msOf(time.Since(t0)), res.status
		time.Sleep(100 * time.Millisecond) // バックアップのあとも少し送ってから止める
		wall := time.Since(t0)
		close(stop)
		wg.Wait()
		sb.Sends = mailOpSummary(lat, errs, wall)
		sb.SentAfter = count(`SELECT COUNT(*) FROM mail_message WHERE status = 'sent'`)
		if res.status != http.StatusCreated {
			t.Fatalf("送っているあいだにバックアップを作れません: %d %s", res.status, res.errorMessage())
		}
		if errs > 0 {
			t.Errorf("バックアップのあいだの送信で %d 回うまくいきませんでした", errs)
		}
		var archive struct {
			Name string `json:"name"`
		}
		res.decode(t, &archive)
		copyPath := extractBackupDB(t, filepath.Join(backupDir, archive.Name))
		if st, err := os.Stat(copyPath); err == nil {
			sb.CopyBytes = st.Size()
		}
		cdb, err := store.Open(copyPath)
		if err != nil {
			t.Fatalf("バックアップの DB の写しを開けません: %v", err)
		}
		defer func() { _ = cdb.Close() }()
		ccount := func(q string) int {
			t.Helper()
			var n int
			if err := cdb.Read().QueryRowContext(ctx, q).Scan(&n); err != nil {
				t.Fatalf("写し: %s: %v", q, err)
			}
			return n
		}
		var integrity string
		if err := cdb.Read().QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
			t.Fatal(err)
		}
		sb.IntegrityOK = integrity == "ok"
		sb.SentInCopy = ccount(`SELECT COUNT(*) FROM mail_message WHERE status = 'sent'`)
		bad := ccount(`SELECT COUNT(*) FROM mail_message m WHERE m.status = 'sent' AND (
                (SELECT COUNT(*) FROM mail_box b WHERE b.message_id = m.id) <> m.recipient_count + 1
             OR (SELECT COUNT(*) FROM mail_recipient x WHERE x.message_id = m.id) <> m.recipient_count)`)
		orphans := ccount(`SELECT COUNT(*) FROM mail_box b LEFT JOIN mail_message m ON m.id = b.message_id WHERE m.id IS NULL OR m.status <> 'sent'`)
		notices := ccount(`SELECT COUNT(*) FROM mail_message m WHERE m.status = 'sent' AND m.subject LIKE 'バックアップ中の送信%'
            AND (SELECT COUNT(*) FROM notification n WHERE n.source_type = 'mail_message' AND n.source_id = m.id) <> 1`)
		sb.Consistent = bad == 0 && orphans == 0 && notices == 0 && sb.SentBefore <= sb.SentInCopy && sb.SentInCopy <= sb.SentAfter
		if !sb.IntegrityOK || !sb.Consistent {
			t.Errorf("バックアップの DB の写し: %s・そろっていない %d・持ち主の無い箱の行 %d・お知らせの数の違う %d・送信済み %d（前 %d・後 %d）",
				integrity, bad, orphans, notices, sb.SentInCopy, sb.SentBefore, sb.SentAfter)
		}
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	rep.HeapMB = float64(mem.HeapAlloc) / (1 << 20)
	out, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", out)
	if path := os.Getenv("GYOMU_PERF_MAIL_OUT"); path != "" {
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
