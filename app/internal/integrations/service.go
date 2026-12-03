package integrations

import (
	"context"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// PayrollSource は、締めた月の勤怠を読む口（attendance.Service が満たす）。
// 試験で差し替えられるように interface にしておく。
type PayrollSource interface {
	PayrollMonths(ctx context.Context, vis rbac.Visibility, label string, employeeIDs []int64) (*attendance.PayrollExport, error)
}

// Service は、給与・会計の書き出しと API 連携の窓口。
//
// 権限の確かめは呼び出し側（HTTP 層）で行い、ここでは
// 「業務として渡してよいデータか」（締め済みか・対応表があるか・二重送信でないか）を確かめる。
type Service struct {
	db *store.DB
	// att は締めた月の勤怠を読む口
	att PayrollSource
	// http は外向きの HTTPS の口（試験では模擬サーバーを指す）
	http HTTPDoer
}

// NewService は Service を作る。
func NewService(db *store.DB, att PayrollSource) *Service {
	return &Service{db: db, att: att}
}

// SetHTTP は外向きの HTTP の口を差し替える（試験の模擬サーバー用）。
func (s *Service) SetHTTP(d HTTPDoer) { s.http = d }

func (s *Service) now() string { return timeutil.NowString() }
