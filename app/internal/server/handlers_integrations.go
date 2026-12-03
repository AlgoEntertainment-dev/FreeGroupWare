package server

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/integrations"
	"gyomu/app/internal/rbac"
)

// 給与・会計ソフト連携の API（利用者の依頼 §12〜§15）。
//
//   - 給与の書き出しは、勤怠を見られる範囲（役割の範囲）で絞る。部署の管理者は、自分の部署の分だけ出せる
//   - 会計は会社全体の数字を扱うため、経路の宣言で「その権限の範囲が全社の人だけ」にしている（wholeCompany）
//   - 相手のサービスとつなぐ・解除するのは、連携の設定の権限を持つ人だけ
//   - 本物の接続はまだ確かめていないため、画面に出す案内は integrations.PreparationNotice をそのまま返す

// ---------------------------------------------------------------------------
// 画面が最初に読む情報
// ---------------------------------------------------------------------------

func (s *Server) handleIntegrationPayrollMeta(w http.ResponseWriter, r *http.Request) error {
	templates, err := s.integrations.PayrollTemplates(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items":     integrations.PayrollItems(),
		"presets":   integrations.PayrollPresets(),
		"templates": templates,
		"encodings": encodingOptions(),
		"delimiters": []map[string]string{
			{"value": integrations.DelimiterComma, "label": integrations.DelimiterLabel(integrations.DelimiterComma)},
			{"value": integrations.DelimiterTab, "label": integrations.DelimiterLabel(integrations.DelimiterTab)},
			{"value": integrations.DelimiterSemicolon, "label": integrations.DelimiterLabel(integrations.DelimiterSemicolon)},
		},
		"unsupported": integrations.UnsupportedProducts,
		"notice":      integrations.PreparationNotice,
	})
	return nil
}

func (s *Server) handleIntegrationAccountingMeta(w http.ResponseWriter, r *http.Request) error {
	templates, err := s.integrations.AccountingTemplates(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items":       integrations.AccountingItems(),
		"presets":     integrations.AccountingPresets(),
		"templates":   templates,
		"sources":     integrations.SourceDefs,
		"encodings":   encodingOptions(),
		"unsupported": integrations.UnsupportedProducts,
		"notice":      integrations.PreparationNotice,
	})
	return nil
}

func encodingOptions() []map[string]string {
	out := []map[string]string{}
	for _, e := range []string{integrations.EncodingUTF8BOM, integrations.EncodingUTF8, integrations.EncodingSJIS} {
		out = append(out, map[string]string{"value": e, "label": integrations.EncodingLabel(e)})
	}
	return out
}

// ---------------------------------------------------------------------------
// 給与ソフト向け CSV
// ---------------------------------------------------------------------------

// payrollVisibility は、給与の書き出しで使う「見える範囲」。
// 勤怠を見る権限の範囲で絞る（部署の外の人を出さない。R-25）。
func (s *Server) payrollVisibility(r *http.Request) (rbac.Visibility, error) {
	return s.visibilityFor(r.Context(), rbac.PermAttendanceRead)
}

func (s *Server) handlePayrollTemplates(w http.ResponseWriter, r *http.Request) error {
	list, err := s.integrations.PayrollTemplates(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"templates": list})
	return nil
}

func (s *Server) handleSavePayrollTemplate(w http.ResponseWriter, r *http.Request) error {
	var in integrations.PayrollTemplateInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if raw := r.PathValue("id"); raw != "" {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		in.ID = id
	}
	id, err := s.integrations.SavePayrollTemplate(r.Context(), in, bizActor(r))
	if err != nil {
		return err
	}
	t, err := s.integrations.PayrollTemplateByID(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, t)
	return nil
}

func (s *Server) handleDeletePayrollTemplate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.integrations.DeletePayrollTemplate(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// sampleUpload は、給与・会計ソフトからもらったサンプル CSV（の 1 行目）を読むための送信。
type sampleUpload struct {
	// ContentBase64 はファイルの中身（そのままのバイト列を base64 にしたもの）
	ContentBase64 string `json:"content_base64"`
	Name          string `json:"name"`
}

// maxSampleBytes は、見出しを読むために受け取るサンプル CSV の上限。
// 見出しの行と見本の 3 行しか使わないため、大きなファイルは要らない。
const maxSampleBytes = 1 << 20

func readSample(w http.ResponseWriter, r *http.Request) (*integrations.DetectedHeader, string, error) {
	var in sampleUpload
	r.Body = http.MaxBytesReader(w, r.Body, 4*maxSampleBytes)
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return nil, "", err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64))
	if err != nil {
		return nil, "", httpx.BadRequest("サンプル CSV を読み取れませんでした。", "もう一度ファイルを選んでください。")
	}
	if len(raw) > maxSampleBytes {
		return nil, "", httpx.UnprocessableEntity("サンプル CSV が大きすぎます（1 MB まで）。")
	}
	d, err := integrations.ReadHeaderRow(raw)
	if err != nil {
		return nil, "", httpx.UnprocessableEntity(err.Error())
	}
	return d, strings.TrimSpace(in.Name), nil
}

// handlePayrollSampleHeaders は、サンプル CSV の見出しからひな型の下書きを作る（保存しない）。
func (s *Server) handlePayrollSampleHeaders(w http.ResponseWriter, r *http.Request) error {
	d, name, err := readSample(w, r)
	if err != nil {
		return err
	}
	if name == "" {
		name = "サンプルから作ったひな型"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"detected": d,
		"draft":    integrations.FromHeaders(d, name),
		"notice": "見出しはそのまま使います。1 列ずつ、" + s.cfg.Brand.DisplayName + "のどの項目を出すかを選んでください。" +
			"選ばなかった列は、いつも空で出ます。",
	})
	return nil
}

func (s *Server) handlePayrollPreview(w http.ResponseWriter, r *http.Request) error {
	var in integrations.PayrollExportInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	vis, err := s.payrollVisibility(r)
	if err != nil {
		return err
	}
	pv, err := s.integrations.PreviewPayroll(r.Context(), vis, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, pv)
	return nil
}

// handlePayrollExport は CSV を返す（確認したうえで押す。書き出しの履歴を残す）。
func (s *Server) handlePayrollExport(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	in := integrations.PayrollExportInput{
		Period:    q.Get("period"),
		Encoding:  q.Get("encoding"),
		Delimiter: q.Get("delimiter"),
		Note:      q.Get("note"),
	}
	if v := q.Get("template_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return httpx.BadRequest("ひな型の指定が正しくありません。", "一覧から選び直してください。")
		}
		in.TemplateID = id
	}
	for _, v := range q["employee_id"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 {
			in.EmployeeIDs = append(in.EmployeeIDs, id)
		}
	}
	vis, err := s.payrollVisibility(r)
	if err != nil {
		return err
	}
	file, err := s.integrations.ExportPayroll(r.Context(), vis, in, bizActor(r))
	if err != nil {
		return err
	}
	writeCSVDownload(w, file.FileName, file.Content)
	return nil
}

func (s *Server) handlePayrollExportHistory(w http.ResponseWriter, r *http.Request) error {
	list, err := s.integrations.PayrollExports(r.Context(), r.URL.Query().Get("period"), queryInt(r, "limit", 50))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"exports": list})
	return nil
}

// writeCSVDownload は、組み立て済みのバイト列をそのまま返す（文字コードは中身に合わせてある）。
func writeCSVDownload(w http.ResponseWriter, name string, content []byte) {
	h := w.Header()
	h.Set("Content-Type", "text/csv")
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", contentDisposition(name))
	h.Set("Content-Length", strconv.Itoa(len(content)))
	_, _ = w.Write(content)
}

// ---------------------------------------------------------------------------
// 会計: 対応表・名前の対応
// ---------------------------------------------------------------------------

func (s *Server) handleAccountingMappings(w http.ResponseWriter, r *http.Request) error {
	ov, err := s.integrations.MappingOverview(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, ov)
	return nil
}

func (s *Server) handleSaveAccountingMapping(w http.ResponseWriter, r *http.Request) error {
	var in integrations.MappingRow
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if _, err := s.integrations.SaveMapping(r.Context(), in, bizActor(r)); err != nil {
		return err
	}
	ov, err := s.integrations.MappingOverview(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, ov)
	return nil
}

func (s *Server) handleDeleteAccountingMapping(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.integrations.DeleteMapping(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleAccountingNames(w http.ResponseWriter, r *http.Request) error {
	kind := r.URL.Query().Get("kind")
	list, err := s.integrations.NameMaps(r.Context(), kind)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"kind": kind, "names": list})
	return nil
}

func (s *Server) handleSaveAccountingNames(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Kind  string                 `json:"kind"`
		Names []integrations.NameMap `json:"names"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := s.integrations.SaveNameMaps(r.Context(), body.Kind, body.Names, bizActor(r)); err != nil {
		return err
	}
	list, err := s.integrations.NameMaps(r.Context(), body.Kind)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"kind": body.Kind, "names": list})
	return nil
}

// ---------------------------------------------------------------------------
// 会計: ひな型
// ---------------------------------------------------------------------------

func (s *Server) handleAccountingTemplates(w http.ResponseWriter, r *http.Request) error {
	list, err := s.integrations.AccountingTemplates(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"templates": list})
	return nil
}

func (s *Server) handleSaveAccountingTemplate(w http.ResponseWriter, r *http.Request) error {
	var in integrations.AccountingTemplateInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if raw := r.PathValue("id"); raw != "" {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		in.ID = id
	}
	id, err := s.integrations.SaveAccountingTemplate(r.Context(), in, bizActor(r))
	if err != nil {
		return err
	}
	t, err := s.integrations.AccountingTemplateByID(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, t)
	return nil
}

func (s *Server) handleDeleteAccountingTemplate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.integrations.DeleteAccountingTemplate(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleAccountingSampleHeaders(w http.ResponseWriter, r *http.Request) error {
	d, name, err := readSample(w, r)
	if err != nil {
		return err
	}
	if name == "" {
		name = "サンプルから作ったひな型"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"detected": d,
		"draft":    integrations.AccountingFromHeaders(d, name),
		"notice": "見出しはそのまま使います。1 列ずつ、" + s.cfg.Brand.DisplayName + "のどの項目を出すかを選んでください。" +
			"選ばなかった列は、いつも空で出ます。",
	})
	return nil
}

// ---------------------------------------------------------------------------
// 会計: 仕訳の候補
// ---------------------------------------------------------------------------

func (s *Server) handleBuildJournals(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	res, err := s.integrations.BuildJournals(r.Context(), body.From, body.To, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleListJournals(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	list, err := s.integrations.Journals(r.Context(), integrations.JournalFilter{
		From: q.Get("from"), To: q.Get("to"), Status: q.Get("status"), Limit: queryInt(r, "limit", 300)})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": list})
	return nil
}

func (s *Server) handleApproveJournals(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		IDs []int64 `json:"ids"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	n, skipped, err := s.integrations.ApproveJournals(r.Context(), body.IDs, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"approved": n, "skipped": skipped})
	return nil
}

func (s *Server) handleCancelJournal(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := s.integrations.CancelJournal(r.Context(), id, body.Reason, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// ---------------------------------------------------------------------------
// 会計: 書き出し
// ---------------------------------------------------------------------------

func (s *Server) handleAccountingPreview(w http.ResponseWriter, r *http.Request) error {
	var in integrations.AccountingExportInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	pv, err := s.integrations.PreviewAccounting(r.Context(), in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, pv)
	return nil
}

func (s *Server) handleAccountingExport(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	in := integrations.AccountingExportInput{
		From: q.Get("from"), To: q.Get("to"), Encoding: q.Get("encoding"),
		Delimiter: q.Get("delimiter"), Note: q.Get("note"),
	}
	if v := q.Get("template_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return httpx.BadRequest("ひな型の指定が正しくありません。", "一覧から選び直してください。")
		}
		in.TemplateID = id
	}
	for _, v := range q["entry_id"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 {
			in.EntryIDs = append(in.EntryIDs, id)
		}
	}
	file, err := s.integrations.ExportAccounting(r.Context(), in, bizActor(r))
	if err != nil {
		return err
	}
	writeCSVDownload(w, file.FileName, file.Content)
	return nil
}

func (s *Server) handleAccountingExportHistory(w http.ResponseWriter, r *http.Request) error {
	list, err := s.integrations.AccountingExports(r.Context(), queryInt(r, "limit", 50))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"exports": list})
	return nil
}

// ---------------------------------------------------------------------------
// API 連携
// ---------------------------------------------------------------------------

func (s *Server) handleIntegrationConnections(w http.ResponseWriter, r *http.Request) error {
	list, err := s.integrations.Connections(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"connections": list,
		"providers":   integrations.Providers(),
		"notice":      integrations.PreparationNotice,
	})
	return nil
}

func (s *Server) handleSaveIntegrationConnection(w http.ResponseWriter, r *http.Request) error {
	var in integrations.ConnectionInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if raw := r.PathValue("id"); raw != "" {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		in.ID = id
	}
	id, err := s.integrations.SaveConnection(r.Context(), in, bizActor(r))
	if err != nil {
		return err
	}
	c, err := s.integrations.ConnectionByID(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

func (s *Server) handleIntegrationAuthorize(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	start, err := s.integrations.StartAuthorization(r.Context(), id, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, start)
	return nil
}

func (s *Server) handleIntegrationComplete(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		State string `json:"state"`
		Code  string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	c, err := s.integrations.CompleteAuthorization(r.Context(), id, body.State, body.Code, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

func (s *Server) handleIntegrationDisconnect(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := s.integrations.Disconnect(r.Context(), id, body.Reason, bizActor(r)); err != nil {
		return err
	}
	c, err := s.integrations.ConnectionByID(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

func (s *Server) handleIntegrationEmployeeMaps(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	list, err := s.integrations.EmployeeMaps(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"employees": list})
	return nil
}

func (s *Server) handleSaveIntegrationEmployeeMaps(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Employees []integrations.EmployeeMap `json:"employees"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := s.integrations.SaveEmployeeMaps(r.Context(), id, body.Employees, bizActor(r)); err != nil {
		return err
	}
	list, err := s.integrations.EmployeeMaps(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"employees": list})
	return nil
}

func (s *Server) handleIntegrationSendPreview(w http.ResponseWriter, r *http.Request) error {
	var in integrations.SendInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	vis, err := s.sendVisibility(r, in.Kind)
	if err != nil {
		return err
	}
	pv, err := s.integrations.PreviewSend(r.Context(), vis, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, pv)
	return nil
}

func (s *Server) handleIntegrationSend(w http.ResponseWriter, r *http.Request) error {
	var in integrations.SendInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	vis, err := s.sendVisibility(r, in.Kind)
	if err != nil {
		return err
	}
	b, err := s.integrations.Send(r.Context(), vis, in, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, b)
	return nil
}

// sendVisibility は、送るものに合わせた「見える範囲」。
// 勤怠は、勤怠を見る権限の範囲で絞る。仕訳は会社全体を扱う（経路の宣言で「全社」の人だけに絞ってある）。
func (s *Server) sendVisibility(r *http.Request, kind string) (rbac.Visibility, error) {
	if kind == "payroll" {
		return s.payrollVisibility(r)
	}
	return rbac.Visibility{All: true}, nil
}

func (s *Server) handleIntegrationBatches(w http.ResponseWriter, r *http.Request) error {
	var connID int64
	if v := r.URL.Query().Get("connection_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return httpx.BadRequest("連携の指定が正しくありません。", "一覧から選び直してください。")
		}
		connID = id
	}
	list, err := s.integrations.Batches(r.Context(), connID, queryInt(r, "limit", 30))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"batches": list})
	return nil
}

func (s *Server) handleIntegrationBatch(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	b, err := s.integrations.BatchByID(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, b)
	return nil
}

func (s *Server) handleIntegrationRetry(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	b, err := s.integrations.BatchByID(r.Context(), id)
	if err != nil {
		return err
	}
	vis, err := s.sendVisibility(r, b.Kind)
	if err != nil {
		return err
	}
	out, err := s.integrations.RetryBatch(r.Context(), vis, id, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleIntegrationCancelBatch(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := s.integrations.CancelBatch(r.Context(), id, body.Reason, bizActor(r)); err != nil {
		return err
	}
	b, err := s.integrations.BatchByID(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, b)
	return nil
}
