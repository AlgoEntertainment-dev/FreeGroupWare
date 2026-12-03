package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/attendance"
)

// ---------------------------------------------------------------------------
// つなぎ先ごとの送り方（アダプター）
// ---------------------------------------------------------------------------
//
// **本物の相手には一度もつないでいない。**（開発者登録とテスト事業所の作成は、会社の方にしかできない）
// ここに書いてある経路・項目名は、相手の公開されたドキュメントから作ったもので、
// **実機での確かめは済んでいない**。経路は設定で差し替えられるようにし、
// 試験は模擬のサーバー（internal/integrations/mockapi）で行う。

// Adapter は、1 つのつなぎ先への送り方。
type Adapter interface {
	// Provider はつなぎ先のコード
	Provider() string
	// SendPayroll は、締めた月の勤怠サマリーを 1 人分送る
	SendPayroll(ctx context.Context, c *apiCall, m *attendance.PayrollMonth, remoteEmployee string) (string, error)
	// SendJournal は、仕訳を 1 件送る
	SendJournal(ctx context.Context, c *apiCall, e *JournalEntry) (string, error)
}

// apiCall は、1 回の送信で使う相手の情報と口。
type apiCall struct {
	http     HTTPDoer
	conn     *Connection
	token    string
	idemKey  string
	officeID string
}

// do は、相手の API を 1 回呼ぶ（冪等の鍵を付ける）。
func (c *apiCall) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	url := strings.TrimRight(c.conn.APIBase, "/") + path
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.idemKey != "" {
		// 相手が冪等の鍵に対応しているかは公開ドキュメントで確かめられなかったが、
		// 付けても害はなく、対応していれば二重登録を止められる
		req.Header.Set("Idempotency-Key", c.idemKey)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, nil, err
	}
	return res.StatusCode, raw, nil
}

// remoteIDOf は、相手の答えから ID を取り出す（いくつかのよくある形をみる）。
func remoteIDOf(raw []byte, keys ...string) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if id := idText(v); id != "" {
				return id
			}
		}
		// 入れ子（{"manual_journal": {"id": 1}}）
		if inner, ok := m[k].(map[string]any); ok {
			if id := idText(inner["id"]); id != "" {
				return id
			}
		}
	}
	return idText(m["id"])
}

func idText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatInt(int64(t), 10)
	}
	return ""
}

// ---------------------------------------------------------------------------
// freee 人事労務
// ---------------------------------------------------------------------------

// freeeHRAdapter は freee 人事労務へ勤怠サマリーを送る。
//
// 経路（公開ドキュメントの構成から。**実機未確認**）:
//
//	PUT {api_base}/api/v1/employees/{employee_id}/work_record_summaries/{year}/{month}
//
// 時間は**分**、実績が無いときは 0（CSV の「freee形式」と同じ決まり）。
type freeeHRAdapter struct{}

func (freeeHRAdapter) Provider() string { return ProviderFreeeHR }

func (freeeHRAdapter) SendPayroll(ctx context.Context, c *apiCall, m *attendance.PayrollMonth, remoteEmployee string) (string, error) {
	if remoteEmployee == "" {
		return "", &apiError{Code: "no_employee_map",
			Text: fmt.Sprintf("%s さんの、相手側の従業員 ID が決まっていません。社員コードの対応付けをしてください。", m.Employee.Name)}
	}
	year, month := splitPeriod(m.Period.Label)
	body := map[string]any{
		"company_id":                             c.officeID,
		"work_days":                              m.WorkDays,
		"total_working_days":                     m.WorkDays,
		"normal_working_days":                    m.ScheduledWorkDays,
		"prescribed_holiday_working_days":        m.HolidayWorkDays,
		"legal_holiday_working_days":             m.LegalHolidayWorkDays,
		"total_working_time_mins":                m.WorkMinutes,
		"normal_working_time_mins":               m.WithinScheduledMinutes,
		"total_overtime_except_normal_work_mins": m.OverMinutes,
		"total_holiday_worked_mins":              m.LegalHolidayMinutes,
		"prescribed_holiday_worked_mins":         m.HolidayMinutes,
		"total_latenight_worked_mins":            m.NightMinutes,
		"within_statutory_overtime_mins":         m.WithinLegalOverMinutes,
		"total_lateness_and_early_leaving_mins":  m.LateMinutes + m.EarlyMinutes,
		"lateness_mins":                          m.LateMinutes,
		"early_leaving_mins":                     m.EarlyMinutes,
		"lateness_days":                          m.LateDays,
		"early_leaving_days":                     m.EarlyDays,
		"absence_days":                           m.AbsentDays,
		"paid_holidays":                          float64(m.PaidLeaveDaysMilli) / 1000.0,
		"start_date":                             m.Period.From,
		"end_date":                               m.Period.To,
	}
	path := fmt.Sprintf("/api/v1/employees/%s/work_record_summaries/%s/%s", remoteEmployee, year, month)
	status, raw, err := c.do(ctx, http.MethodPut, path, body)
	if err != nil {
		return "", &apiError{Code: "network", Text: err.Error(), Retryable: true}
	}
	if status >= 300 {
		return "", classify(status, raw)
	}
	return remoteIDOf(raw, "work_record_summary", "id"), nil
}

func (freeeHRAdapter) SendJournal(context.Context, *apiCall, *JournalEntry) (string, error) {
	return "", &apiError{Code: "unsupported", Text: "freee人事労務へ仕訳は送れません。"}
}

func splitPeriod(label string) (year, month string) {
	if len(label) >= 7 {
		return label[0:4], strings.TrimPrefix(label[5:7], "0")
	}
	return label, ""
}

// ---------------------------------------------------------------------------
// freee 会計
// ---------------------------------------------------------------------------

// freeeAccAdapter は freee 会計へ振替伝票（manual_journals）を送る。
//
// 経路（公開ドキュメントの構成から。**実機未確認**）:
//
//	POST {api_base}/api/1/manual_journals
//
// 勘定科目・税区分は、相手に登録してある**名前**で対応表に書いてもらい、
// 送る前に相手の一覧（/api/1/account_items・/api/1/taxes）で ID に直す。
// 名前が見つからなければ送らない（相手側に新しい科目を作らせない）。
type freeeAccAdapter struct {
	accounts map[string]string
	taxes    map[string]string
}

func (a *freeeAccAdapter) Provider() string { return ProviderFreeeAcc }

func (a *freeeAccAdapter) SendPayroll(context.Context, *apiCall, *attendance.PayrollMonth, string) (string, error) {
	return "", &apiError{Code: "unsupported", Text: "freee会計へ勤怠は送れません。"}
}

func (a *freeeAccAdapter) SendJournal(ctx context.Context, c *apiCall, e *JournalEntry) (string, error) {
	if err := a.load(ctx, c); err != nil {
		return "", err
	}
	details := make([]map[string]any, 0, len(e.Lines))
	for _, l := range e.Lines {
		accountID, ok := a.accounts[l.Account]
		if !ok {
			return "", &apiError{Code: "account_not_found",
				Text: fmt.Sprintf("勘定科目「%s」が freee 会計に見つかりません。対応表の名前を、freee に登録してある名前に直してください。", l.Account)}
		}
		d := map[string]any{
			"entry_side":      l.Side,
			"account_item_id": accountID,
			"amount":          l.Amount,
			"description":     l.Memo,
		}
		if l.TaxCategory != "" {
			taxID, ok := a.taxes[l.TaxCategory]
			if !ok {
				return "", &apiError{Code: "tax_not_found",
					Text: fmt.Sprintf("税区分「%s」が freee 会計に見つかりません。対応表の名前を直してください。", l.TaxCategory)}
			}
			d["tax_code"] = taxID
		}
		if l.Partner != "" {
			d["partner_name"] = l.Partner
		}
		if l.Department != "" {
			d["section_name"] = l.Department
		}
		details = append(details, d)
	}
	body := map[string]any{
		"company_id": c.officeID,
		"issue_date": e.EntryDate,
		"details":    details,
		// 相手側でこちらの記録と結び付けるための手がかり（摘要に入れる）
		"receipt_ids": []any{},
	}
	status, raw, err := c.do(ctx, http.MethodPost, "/api/1/manual_journals", body)
	if err != nil {
		return "", &apiError{Code: "network", Text: err.Error(), Retryable: true}
	}
	if status >= 300 {
		return "", classify(status, raw)
	}
	return remoteIDOf(raw, "manual_journal", "id"), nil
}

// load は、勘定科目と税区分の「名前 → ID」を相手から読む（1 回の送信で 1 度だけ）。
func (a *freeeAccAdapter) load(ctx context.Context, c *apiCall) error {
	if a.accounts != nil {
		return nil
	}
	a.accounts = map[string]string{}
	a.taxes = map[string]string{}
	for _, item := range []struct {
		path string
		key  string
		dst  map[string]string
	}{
		{"/api/1/account_items?company_id=" + c.officeID, "account_items", a.accounts},
		{"/api/1/taxes/codes", "taxes", a.taxes},
	} {
		status, raw, err := c.do(ctx, http.MethodGet, item.path, nil)
		if err != nil {
			return &apiError{Code: "network", Text: err.Error(), Retryable: true}
		}
		if status >= 300 {
			return classify(status, raw)
		}
		var res map[string][]map[string]any
		if err := json.Unmarshal(raw, &res); err != nil {
			return &apiError{Code: "invalid", Text: "相手の一覧を読めませんでした。"}
		}
		for _, row := range res[item.key] {
			name := ""
			for _, k := range []string{"name", "name_ja", "display_category"} {
				if v, ok := row[k].(string); ok && v != "" {
					name = v
					break
				}
			}
			if id := idText(row["id"]); name != "" && id != "" {
				item.dst[name] = id
			} else if code := idText(row["code"]); name != "" && code != "" {
				item.dst[name] = code
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// マネーフォワード クラウド会計
// ---------------------------------------------------------------------------

// mfAccAdapter はマネーフォワード クラウド会計へ仕訳を送る。
//
// 経路は公開ページで確かめられなかったため、**設定で決める**（api_base + /journals）。
// 相手の画面でアプリを登録するときに分かった経路を、連携の設定に入れてもらう。
type mfAccAdapter struct{}

func (mfAccAdapter) Provider() string { return ProviderMFAcc }

func (mfAccAdapter) SendPayroll(context.Context, *apiCall, *attendance.PayrollMonth, string) (string, error) {
	return "", &apiError{Code: "unsupported", Text: "マネーフォワード クラウド会計へ勤怠は送れません。"}
}

func (mfAccAdapter) SendJournal(ctx context.Context, c *apiCall, e *JournalEntry) (string, error) {
	items := make([]map[string]any, 0, len(e.Lines))
	for _, l := range e.Lines {
		items = append(items, map[string]any{
			"side":          l.Side,
			"item_name":     l.Account,
			"sub_item_name": l.SubAccount,
			"excise_name":   l.TaxCategory,
			"department":    l.Department,
			"partner":       l.Partner,
			"value":         l.Amount,
			"tax_value":     l.TaxAmount,
			"description":   l.Memo,
		})
	}
	body := map[string]any{
		"journal": map[string]any{
			"recognized_at": e.EntryDate,
			"number":        strconv.FormatInt(e.ID, 10),
			"memo":          e.Memo,
			"items":         items,
		},
	}
	status, raw, err := c.do(ctx, http.MethodPost, "/journals", body)
	if err != nil {
		return "", &apiError{Code: "network", Text: err.Error(), Retryable: true}
	}
	if status >= 300 {
		return "", classify(status, raw)
	}
	return remoteIDOf(raw, "journal", "id"), nil
}

// adapterFor はつなぎ先のアダプターを返す。
func adapterFor(provider string) (Adapter, error) {
	switch provider {
	case ProviderFreeeHR:
		return freeeHRAdapter{}, nil
	case ProviderFreeeAcc:
		return &freeeAccAdapter{}, nil
	case ProviderMFAcc:
		return mfAccAdapter{}, nil
	}
	def, _ := Provider(provider)
	return nil, &apiError{Code: "unsupported",
		Text: fmt.Sprintf("%s とは API でつなげません（%s）。", ProviderName(provider), def.Status)}
}
