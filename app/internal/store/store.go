// Package store は SQLite への接続とマイグレーションを担う。
//
// 接続方針
//   - 純 Go ドライバ modernc.org/sqlite を使い、CGO なしで単一 exe を作れるようにする
//   - WAL モードで「複数の読み取り + 1 つの書き込み」を許す
//   - 書き込み用の接続プールは 1 本に固定し、プロセス内の書き込みを直列化する。
//     これにより SQLITE_BUSY とロック昇格によるデッドロックを構造的に避ける
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite" // 純 Go の SQLite ドライバ
)

// Queryer は *sql.DB と *sql.Tx の共通部分。
//
// これを引数に取ることで、同じ関数をトランザクションの内外どちらからでも呼べる。
// 「監査ログを業務更新と同じトランザクションで書く」といった要求に必要。
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// DB は読み取り用と書き込み用の接続プールを束ねる。
type DB struct {
	read  *sql.DB
	write *sql.DB
	path  string
}

// ErrConflict は楽観ロックによる更新競合を表す。
// HTTP 層はこれを 409 に対応づける。
var ErrConflict = errors.New("更新が競合しました")

// ErrNotFound は対象が存在しない（または論理削除済み）ことを表す。
var ErrNotFound = errors.New("対象が見つかりません")

// ErrDryRun は、確かめだけ（WithDryRun）の取引が最後まで通ったこと（確定せずに巻き戻した）を表す。
var ErrDryRun = errors.New("確かめだけのため、変更は取り消しました")

type dryRunKey struct{}

// WithDryRun は、この文脈で始める取引（Tx）を、最後まで通っても確定せずに巻き戻す文脈を返す。
// 削除できるか（関連データ・確定済み・権限）を、本当の削除と同じ道で確かめるときに使う。
// 取引の中で失敗すればその誤りを、最後まで通れば ErrDryRun を返す。取引の外の書き込み（Write().Exec）は巻き戻せないため、
// 確かめに使う処理は、変更をすべて Tx の中で行うこと。
func WithDryRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, dryRunKey{}, true)
}

// IsDryRun は、確かめだけの文脈かを返す。
func IsDryRun(ctx context.Context) bool {
	v, _ := ctx.Value(dryRunKey{}).(bool)
	return v
}

// Open はデータベースを開く。ファイルが無ければ作成する。
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("データ保存先 %s を作成できません: %w", dir, err)
		}
	}

	// 読み取り用: 複数接続を許可する
	read, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, fmt.Errorf("データベースを開けません: %w", err)
	}
	read.SetMaxOpenConns(8)
	read.SetMaxIdleConns(8)

	// 書き込み用: 1 接続に固定する
	write, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		_ = read.Close()
		return nil, fmt.Errorf("データベースを開けません: %w", err)
	}
	write.SetMaxOpenConns(1)
	write.SetMaxIdleConns(1)

	db := &DB{read: read, write: write, path: path}

	if err := db.verify(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// dsn は接続文字列を組み立てる。
//
// _txlock=immediate は、トランザクション開始時点で書き込みロックを取得させる指定。
// 読み取りで始めたトランザクションが途中で書き込みへ昇格する際のデッドロックを防ぐ。
func dsn(path string, forWrite bool) string {
	// journal_mode=WAL   : 読み取りと書き込みを同時に行えるようにする
	// busy_timeout=5000  : ロック待ちで即エラーにせず 5 秒待つ
	// foreign_keys=1     : 外部キー制約を有効にする（SQLite は既定で無効）
	// synchronous=NORMAL : WAL では NORMAL で十分な耐久性が得られる
	// secure_delete=FAST : 消した行の中身を、空いたページに残しにくくする（入出力が増えない範囲で上書きする）
	s := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=secure_delete(FAST)"
	if forWrite {
		s += "&_txlock=immediate"
	}
	return s
}

// verify は接続できることと主要な PRAGMA が効いていることを確かめる。
func (db *DB) verify() error {
	ctx := context.Background()

	var fk int
	if err := db.write.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		return fmt.Errorf("データベースへ接続できません: %w", err)
	}
	if fk != 1 {
		return errors.New("外部キー制約を有効にできませんでした")
	}

	var mode string
	if err := db.write.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return fmt.Errorf("ジャーナルモードを確認できません: %w", err)
	}
	// メモリ DB（テスト用）では WAL にならないため、そこは許容する
	if mode != "wal" && mode != "memory" {
		return fmt.Errorf("ジャーナルモードを WAL にできませんでした（現在: %s）", mode)
	}

	// 消した行の中身を残しにくくする設定（FAST = 2）が、書き込みと読み取りの両方の接続で効いていること
	for _, pool := range []*sql.DB{db.write, db.read} {
		var sd int
		if err := pool.QueryRowContext(ctx, "PRAGMA secure_delete").Scan(&sd); err != nil {
			return fmt.Errorf("secure_delete の設定を確認できません: %w", err)
		}
		if sd != secureDeleteFast {
			return fmt.Errorf("secure_delete を FAST にできませんでした（現在: %d）", sd)
		}
	}
	return nil
}

// secureDeleteFast は PRAGMA secure_delete の FAST の値。
const secureDeleteFast = 2

// SecureDeleteMode は、接続の secure_delete の値を返す（0: しない・1: する・2: FAST）。試験と起動の確かめに使う。
func (db *DB) SecureDeleteMode(ctx context.Context) (write, read int, err error) {
	if err = db.write.QueryRowContext(ctx, "PRAGMA secure_delete").Scan(&write); err != nil {
		return 0, 0, err
	}
	err = db.read.QueryRowContext(ctx, "PRAGMA secure_delete").Scan(&read)
	return write, read, err
}

// Read は読み取り用の接続プールを返す。
func (db *DB) Read() *sql.DB { return db.read }

// Write は書き込み用の接続プールを返す。単発の書き込み以外は Tx を使うこと。
func (db *DB) Write() *sql.DB { return db.write }

// Path はデータベースファイルのパスを返す。
func (db *DB) Path() string { return db.path }

// Tx は書き込みトランザクションを実行する。
// fn が error を返すか panic した場合はロールバックする。
func (db *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("トランザクションを開始できません: %w", err)
	}

	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()

	// OnCommit で登録された処理は、確定しても巻き戻しても最後に片付ける
	defer commitHooks.Delete(tx)

	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	// 確かめだけ（WithDryRun）のときは、最後まで通っても確定せずに巻き戻す（削除できるかを、本当の削除と同じ道で確かめる）
	if IsDryRun(ctx) {
		_ = tx.Rollback()
		return ErrDryRun
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("トランザクションを確定できません: %w", err)
	}
	runCommitHooks(tx)
	return nil
}

// ---------------------------------------------------------------------------
// 確定後の処理
// ---------------------------------------------------------------------------

// commitHooks はトランザクションごとの「確定後に行う処理」の一覧。
var commitHooks sync.Map // *sql.Tx → *hookList

type hookList struct {
	mu  sync.Mutex
	fns []func()
}

// OnCommit は、トランザクションが確定したあとに実行する処理を登録する。
//
// 巻き戻された場合は実行されない。DB の外にあるもの（ファイルなど）を
// 「確定したときだけ」更新したい場合に使う。例: 採番の控えファイルへの記録。
// DB.Tx で始めたトランザクションでのみ有効。
func OnCommit(tx *sql.Tx, fn func()) {
	v, _ := commitHooks.LoadOrStore(tx, &hookList{})
	hl := v.(*hookList)
	hl.mu.Lock()
	hl.fns = append(hl.fns, fn)
	hl.mu.Unlock()
}

func runCommitHooks(tx *sql.Tx) {
	v, ok := commitHooks.Load(tx)
	if !ok {
		return
	}
	hl := v.(*hookList)
	hl.mu.Lock()
	fns := append([]func(){}, hl.fns...)
	hl.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// QuickCheck は起動時の簡易な整合性確認を行う。
//
// 破損した DB のまま業務を続けると被害が広がるため、起動の可否判断に使う。
// integrity_check より速く、起動時に毎回実行できる。
func (db *DB) QuickCheck(ctx context.Context) error {
	rows, err := db.read.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("整合性を確認できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return err
		}
		if result != "ok" {
			return fmt.Errorf("データベースに問題が見つかりました: %s", result)
		}
	}
	return rows.Err()
}

// Close は接続を閉じる。
func (db *DB) Close() error {
	var firstErr error
	if db.write != nil {
		if err := db.write.Close(); err != nil {
			firstErr = err
		}
	}
	if db.read != nil {
		if err := db.read.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Checkpoint は WAL の内容を本体ファイルへ書き戻す。
// バックアップの直前に呼ぶことで、取りこぼしを減らす。
func (db *DB) Checkpoint(ctx context.Context) error {
	_, err := db.write.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

// IntegrityCheck はデータベースの整合性を確認する。
// 復元前の検証で使う。
func (db *DB) IntegrityCheck(ctx context.Context) error {
	rows, err := db.read.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("整合性を確認できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return err
		}
		if result != "ok" {
			return fmt.Errorf("データベースに問題が見つかりました: %s", result)
		}
	}
	return rows.Err()
}
