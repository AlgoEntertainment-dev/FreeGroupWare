package server

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"gyomu/app/internal/documents"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 受け取るファイルの共通の口（ウイルス検査）
// ---------------------------------------------------------------------------

// fileActor は、ファイルを送った人（検査の記録に残す）。
func fileActor(r *http.Request) filescan.Actor {
	e := auditEntryBase(r)
	return filescan.Actor{UserID: e.ActorUserID, LoginID: e.ActorLoginID, IP: e.IP, UserAgent: e.UserAgent, RequestID: e.RequestID}
}

// canSeeScanDetail は、受け付けなかった理由の詳しいこと（見つかった脅威の名前・検査器の名前）を見せてよい人か
// （管理者と、ウイルス検査の画面・操作履歴を見られる人）。
func canSeeScanDetail(r *http.Request) bool {
	p := principalFrom(r.Context())
	return p != nil && (p.IsAdmin() || p.Has(rbac.PermAuditRead))
}

// fileIntakeError は、受け取りの口が、名前・形式の理由のほかで受け付けなかったことを応答にする（当てはまらなければ nil）。
//   - ウイルスの検査で受け付けなかった（見つかった・検査器を使えない・時間切れ・失敗）: 一般の利用者には
//     「安全を確かめられなかった」ことだけを返す。管理者には、見つかった脅威の名前・検査器の名前と対処を返す
//   - 空き容量が足りない・通信が途中で切れた: それぞれの案内
//
// 受け取ったファイルを置いた場所・検査器の出力は、だれにも返さない。field は画面の項目の名前（添付は file、共有資料は files）。
func fileIntakeError(r *http.Request, err error, name, field string) *httpx.APIError {
	// 置き場を使えない・容量の上限に達した
	if e := fileStorageError(r, err); e != nil {
		return e
	}
	label := filescan.DisplayName(name)
	var se *filescan.ScanError
	switch {
	case errors.As(err, &se):
		e := &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "file_unsafe"}
		if canSeeScanDetail(r) {
			e.Message, e.Remedy = se.AdminMessage(), se.AdminRemedy()
		} else {
			e.Message, e.Remedy = filescan.ErrUnsafe.Error()+"。", filescan.UserRemedy
		}
		if label != "" {
			e.Message = fmt.Sprintf("「%s」: %s", label, e.Message)
		}
		return e.WithField(field, filescan.ErrUnsafe.Error()+"。")
	case errors.Is(err, filescan.ErrNoSpace):
		return &httpx.APIError{Status: http.StatusInsufficientStorage, Code: "storage_full", Message: filescan.ErrNoSpace.Error() + "。",
			Remedy: "管理者は、保存先のドライブの空きを増やすか、「保存・バックアップ設定」で保存先を確かめてください。すでに登録したものはそのまま残っています。"}
	case errors.Is(err, filescan.ErrInterrupted):
		return &httpx.APIError{Status: http.StatusBadRequest, Code: "upload_interrupted", Message: filescan.ErrInterrupted.Error() + "。",
			Remedy: "通信の状態を確かめて、もう一度登録してください。途中まで受け取ったファイルは残していません。"}
	}
	return nil
}

// fileScanPolicy は、受け付ける形式の決まり（画面に出す）。
type fileScanPolicy struct {
	AllowedExt []string `json:"allowed_ext"`
	// IgnoredExt は、設定の許可リストにあっても受け付けない拡張子（危険な形式・中身を確かめられない形式）
	IgnoredExt  []string `json:"ignored_ext"`
	AllowedText string   `json:"allowed_text"`
	MaxBytes    int64    `json:"max_bytes"`
}

// fileScanStatus は「ウイルス検査」の画面に出す状態。
type fileScanStatus struct {
	Scanner filescan.Status `json:"scanner"`
	// Probe は、害の無い小さなファイルで実際に検査できたかの、最後の確かめ
	Probe          *filescan.ProbeResult `json:"probe"`
	TimeoutSeconds int                   `json:"timeout_seconds"`
	// WhenUnavailable は、検査できないときの扱い（いつも reject＝受け付けない。変える設定は無い）
	WhenUnavailable string             `json:"when_unavailable"`
	Attachment      fileScanPolicy     `json:"attachment"`
	Documents       fileScanPolicy     `json:"documents"`
	Summary         filescan.Summary   `json:"summary"`
	Recent          []filescan.ScanRow `json:"recent"`
}

// probeMaxAge は、画面を開いたときに試しの検査をやり直すまでの時間。
const probeMaxAge = 10 * time.Minute

// handleFileScanStatus は、ウイルスの検査器の状態（名前・エンジンと定義の版・最後に検査した日時）と、最近受け付けなかったファイルを返す。
func (s *Server) handleFileScanStatus(w http.ResponseWriter, r *http.Request) error {
	return s.writeFileScanStatus(w, r, false)
}

// handleFileScanCheck は、害の無い小さなファイルで、検査器が実際に検査できるかをいま確かめてから、状態を返す。
func (s *Server) handleFileScanCheck(w http.ResponseWriter, r *http.Request) error {
	return s.writeFileScanStatus(w, r, true)
}

func (s *Server) writeFileScanStatus(w http.ResponseWriter, r *http.Request, force bool) error {
	ctx := r.Context()
	in := s.fileScan
	probe := in.LastProbe()
	if force || probe == nil || probeStale(probe) {
		res := in.Probe(ctx)
		probe = &res
	}
	sum, err := filescan.Summarize(ctx, s.db.Read(), timeutil.Format(timeutil.Now().AddDate(0, 0, -30)))
	if err != nil {
		return err
	}
	recent, err := filescan.Recent(ctx, s.db.Read(), true, 50)
	if err != nil {
		return err
	}
	out := fileScanStatus{
		Scanner: in.Scanner().Status(ctx), Probe: probe, TimeoutSeconds: int(in.Timeout() / time.Second), WhenUnavailable: "reject",
		Documents: fileScanPolicy{AllowedExt: documents.Policy().AllowedExts(), IgnoredExt: []string{},
			AllowedText: documents.AllowedText, MaxBytes: s.documents.Files().MaxBytes()},
		Summary: sum, Recent: recent,
	}
	if s.attach != nil {
		out.Attachment = fileScanPolicy{AllowedExt: s.attach.AllowedExt(), IgnoredExt: nonNilStrings(s.attach.IgnoredExt()),
			MaxBytes: s.attach.MaxBytes()}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func probeStale(p *filescan.ProbeResult) bool {
	t, err := timeutil.Parse(p.CheckedAt)
	return err != nil || timeutil.Now().Sub(t) > probeMaxAge
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
