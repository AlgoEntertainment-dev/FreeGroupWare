package main

// 開発・検証のためのテスト用の時計（日付の境目を確かめる）。
//
// 業務の DB の日時を書き換えず、Windows の時計も変えずに、月末・年度末・うるう日などの動きを
// 画面から確かめるための起動の仕方。本番では使わない。守り:
//   - 起動の引数 -test-clock を付けたときだけ受け付ける（環境変数だけでは有効にならず、起動もしない）
//   - 既定のデータの置き場所（本番の業務データ）では使えない。GYOMU_DATA_DIR で検証用のフォルダを指定する
//   - 使っている間は、起動の表示・警告のログ・操作履歴・画面の上の案内（bootstrap の test_clock）で知らせる
//   - 時計の使い方が前回の起動から変わったら、ログイン中のセッションを失効させ、ログインの失敗の記録を消す
//     （ずらした時計で作ったセッションの期限・失敗の時刻を、別の時計へ持ち越さない）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/config"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

const (
	// envTestNow は、業務の時計を合わせる時刻（GYOMU_TEST_NOW。例 2027-03-31T23:55:00+09:00）。
	envTestNow = "TEST_NOW"
	// envTestOffset は、業務の時計のずれ（GYOMU_TEST_CLOCK_OFFSET。例 +400d・-36h・-3d12h）。
	envTestOffset = "TEST_CLOCK_OFFSET"
	// clockModeKey は、前回の起動の時計の使い方を残す app_setting の鍵（"" は OS の時計）。
	clockModeKey = "clock.test_mode"
)

// testClock は、開発・検証の起動で使うテスト用の時計（OS の時計にずれを足す。時間は同じ速さで進む）。
type testClock struct {
	Offset time.Duration
	// Source は指定の出どころ（例 GYOMU_TEST_CLOCK_OFFSET=+400d）。操作履歴と表示に使う
	Source string
}

// resolveTestClock は、起動の引数と環境変数からテスト用の時計を決める（使わないなら nil）。
func resolveTestClock(flagOn bool, cfg config.Config, getenv func(string) string, realNow time.Time) (*testClock, error) {
	nowKey, offKey := branding.EnvPrefix+envTestNow, branding.EnvPrefix+envTestOffset
	nowRaw, offRaw := strings.TrimSpace(getenv(nowKey)), strings.TrimSpace(getenv(offKey))
	if !flagOn {
		if nowRaw != "" || offRaw != "" {
			return nil, fmt.Errorf("%s・%s は、開発・検証の起動（-test-clock を付けた起動）のときだけ使えます。"+
				"ふだんの起動では消してから起動してください", nowKey, offKey)
		}
		return nil, nil
	}
	if isDefaultDataDir(cfg.Storage.DataDir) {
		return nil, fmt.Errorf("テスト用の時計は、既定のデータの置き場所（%s。本番の業務データ）では使えません。"+
			"GYOMU_DATA_DIR で検証用のフォルダを指定してください", cfg.Storage.DataDir)
	}
	tc := &testClock{}
	switch {
	case nowRaw != "" && offRaw != "":
		return nil, fmt.Errorf("%s と %s は、どちらか一方だけを指定してください", nowKey, offKey)
	case nowRaw != "":
		t, err := time.Parse(time.RFC3339, nowRaw)
		if err != nil {
			return nil, fmt.Errorf("%s の形が正しくありません: %q（例 2027-03-31T23:55:00+09:00。時差まで書いてください）", nowKey, nowRaw)
		}
		tc.Offset, tc.Source = t.Sub(realNow), nowKey+"="+nowRaw
	case offRaw != "":
		d, err := parseClockOffset(offRaw)
		if err != nil {
			return nil, fmt.Errorf("%s の形が正しくありません: %q（例 +400d・-36h・-3d12h）", offKey, offRaw)
		}
		tc.Offset, tc.Source = d, offKey+"="+offRaw
	default:
		return nil, fmt.Errorf("-test-clock には、%s（例 2027-03-31T23:55:00+09:00）か %s（例 +400d・-36h）のどちらかが要ります", nowKey, offKey)
	}
	if y := realNow.Add(tc.Offset).In(timeutil.JST).Year(); y < 2000 || y > 2099 {
		return nil, fmt.Errorf("テスト用の時計の時刻が %d 年になります。2000〜2099 年の範囲にしてください", y)
	}
	return tc, nil
}

// parseClockOffset は「+400d」「-36h」「90m」「-3d12h」のような時計のずれを読む（日は 24 時間）。
func parseClockOffset(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	neg := false
	switch {
	case strings.HasPrefix(s, "-"):
		neg, s = true, s[1:]
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	}
	if s == "" {
		return 0, errors.New("ずれが空です")
	}
	var d time.Duration
	if i := strings.Index(s, "d"); i >= 0 {
		n, err := strconv.Atoi(s[:i])
		if err != nil || n < 0 || n > 36600 {
			return 0, fmt.Errorf("日数が正しくありません: %q", raw)
		}
		d, s = time.Duration(n)*24*time.Hour, s[i+1:]
	}
	if s != "" {
		x, err := time.ParseDuration(s)
		if err != nil || x < 0 || strings.ContainsAny(s, "+-") {
			return 0, fmt.Errorf("時間が正しくありません: %q", raw)
		}
		d += x
	}
	if neg {
		d = -d
	}
	return d, nil
}

// isDefaultDataDir は、データの置き場所が既定の場所（インストールした本番の置き場所）かを返す。
func isDefaultDataDir(dir string) bool {
	def, err := filepath.Abs(config.DefaultDataDir())
	if err != nil {
		return false
	}
	cur, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(cur), filepath.Clean(def))
}

func (tc *testClock) clock() timeutil.Clock { return timeutil.OffsetClock{Offset: tc.Offset} }

// mode は app_setting に残す時計の使い方（OS の時計は ""）。ずれが変われば別の使い方とみなす。
func (tc *testClock) mode() string {
	if tc == nil {
		return ""
	}
	return "offset:" + strconv.FormatInt(int64(tc.Offset/time.Second), 10)
}

// install は業務の時計をテスト用の時計に差し替え、警告をログへ出す（nil なら何もしない）。戻り値で元に戻す。
func (tc *testClock) install() (restore func()) {
	if tc == nil {
		return func() {}
	}
	restore = timeutil.Use(tc.clock())
	slog.Warn("テスト用の時計で動いています（開発・検証用。本番のデータでは使わないでください）",
		"business_now", timeutil.NowString(), "real_now", time.Now().UTC().Format(time.RFC3339),
		"offset", tc.Offset.String(), "source", tc.Source)
	return restore
}

// printBanner は起動の表示に、テスト用の時計で動いていることを足す（nil なら何もしない）。
func (tc *testClock) printBanner() {
	if tc == nil {
		return
	}
	fmt.Printf("  ※ テスト用の時計で動いています（業務の時刻 %s・%s）。\n"+
		"     打刻・締め・採番・休暇・期限・セッションの日時がずれます。本番のデータでは使わないでください。\n\n",
		jstText(timeutil.Now()), tc.Source)
}

func jstText(t time.Time) string { return t.In(timeutil.JST).Format("2006/01/02 15:04:05") }

// recordClockMode は、テスト用の時計で起動したこと・やめたことを操作履歴に残す。
//
// 時計の使い方が前回の起動から変わったときは、ログイン中のセッションを失効させ、ログインの失敗の記録を消す。
// ずらした時計で作ったセッションの期限（最後の操作から 12 時間）やロックの時刻が、別の時計では長く残るため。
// ふだんの起動（前回も今回も OS の時計）では、何もしない。
func recordClockMode(ctx context.Context, db *store.DB, tc *testClock, realNow time.Time) error {
	mode := tc.mode()
	prev := readSetting(ctx, db, clockModeKey)
	changed := prev != mode
	if !changed && tc == nil {
		return nil
	}
	return db.Tx(ctx, func(tx *sql.Tx) error {
		var revoked, cleared int64
		now := timeutil.NowString()
		if changed {
			res, err := tx.ExecContext(ctx, `UPDATE user_session SET revoked_at = ? WHERE revoked_at IS NULL`, now)
			if err != nil {
				return err
			}
			revoked, _ = res.RowsAffected()
			if res, err = tx.ExecContext(ctx, `DELETE FROM auth_failure`); err != nil {
				return err
			}
			cleared, _ = res.RowsAffected()
			// ロックの状態も消す（時計が飛ぶと locked_until の意味が変わるため）
			if _, err = tx.ExecContext(ctx, `DELETE FROM auth_lock_state`); err != nil {
				return err
			}
			// 古い版の失敗の記録（ログインの記録の表）も片付ける
			if _, err = tx.ExecContext(ctx, `DELETE FROM login_attempt WHERE succeeded = 0`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
                ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				clockModeKey, mode, now); err != nil {
				return err
			}
			slog.Warn("時計の使い方が前回の起動から変わったため、ログイン中のセッションを失効させました",
				"sessions_revoked", revoked, "login_failures_cleared", cleared)
		}
		detail := map[string]any{"previous_mode": prev, "mode": mode, "real_now": realNow.UTC().Format(time.RFC3339),
			"sessions_revoked": revoked, "login_failures_cleared": cleared}
		summary := "テスト用の時計をやめ、OS の時計に戻して起動しました"
		if tc != nil {
			detail["source"], detail["offset_seconds"], detail["business_now"] = tc.Source, int64(tc.Offset/time.Second), now
			summary = fmt.Sprintf("テスト用の時計で起動しました（業務の時刻 %s・実際の時刻 %s・%s）",
				jstText(timeutil.Now()), jstText(realNow), tc.Source)
		}
		if revoked > 0 {
			summary += fmt.Sprintf("。時計の使い方が変わったため、ログイン中のセッション %d 件を失効させました", revoked)
		}
		return audit.Write(ctx, tx, audit.Entry{
			Action: audit.ActionSettingUpdate, TargetType: "test_clock", Summary: summary, Detail: detail,
		})
	})
}
