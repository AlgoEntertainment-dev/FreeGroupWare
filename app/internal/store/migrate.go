package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gyomu/app/internal/timeutil"
)

// マイグレーション SQL は実行ファイルへ埋め込む。
// 利用者に別途 CLI を実行させないため。
//
//go:embed migrations/*.sql
var migrationFS embed.FS

// Migration は 1 つのマイグレーションを表す。
type Migration struct {
	Version  int
	Name     string
	FileName string
	SQL      string
	Checksum string
}

// AppliedMigration は適用済みの記録。
type AppliedMigration struct {
	Version   int
	Name      string
	Checksum  string
	AppliedAt string
}

var migrationFileRE = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)

// LoadMigrations は埋め込まれた SQL を読み込み、バージョン順に並べて返す。
func LoadMigrations() ([]Migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("マイグレーションを読み込めません: %w", err)
	}

	var list []Migration
	seen := map[int]string{}

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		m := migrationFileRE.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("マイグレーションのファイル名が規約に合いません: %s（例: 0003_add_customer.sql）", e.Name())
		}
		version, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, fmt.Errorf("マイグレーション番号を解釈できません: %s", e.Name())
		}
		if prev, dup := seen[version]; dup {
			return nil, fmt.Errorf("マイグレーション番号が重複しています: %d（%s と %s）", version, prev, e.Name())
		}
		seen[version] = e.Name()

		body, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, fmt.Errorf("マイグレーション %s を読み込めません: %w", e.Name(), err)
		}
		body = normalizeNewlines(body)
		sum := sha256.Sum256(body)

		list = append(list, Migration{
			Version:  version,
			Name:     m[2],
			FileName: e.Name(),
			SQL:      string(body),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}

	sort.Slice(list, func(i, j int) bool { return list[i].Version < list[j].Version })
	return list, nil
}

// commentOnlyRewrites は、SQL の文は変えずにコメントだけを書き換えたマイグレーションの、書き換える前のチェックサム。
// 前の版で適用したデータベースは、この値を記録している。コメントだけの違いなので、スキーマは食い違わない。
// ここに足してよいのは、コメントだけを書き換えたときだけ（SQL の文を変えたときは、新しい番号のマイグレーションを足す）。
var commentOnlyRewrites = map[int]string{
	65: "046f83c94ab6b3c6c6625ce172d7d3e170c05e6fd3828cd6a05eb5e43453e7b2", // 製品名のコメント
	66: "e4f7b3fc54f31da681110513566f823d087b1873ee2d331dd35dc728639575a9", // 製品名のコメント
	67: "f7cc23f4e9aeaf10c0a7da8f19861e80417b4ec95e2434c1416600aaa2372a53", // 製品名のコメント
}

// commentOnlyRewrite は、適用時のチェックサムが、コメントだけを書き換える前の値か。
func commentOnlyRewrite(version int, applied string) bool {
	before, ok := commentOnlyRewrites[version]
	return ok && applied == before
}

// normalizeNewlines は改行を LF にそろえる。
// Windows でリポジトリを取り出したときに改行が CRLF に変わっても、チェックサムが変わらない（既存の DB で起動できる）ように。
func normalizeNewlines(b []byte) []byte {
	return []byte(strings.ReplaceAll(string(b), "\r\n", "\n"))
}

// ensureMigrationTable は管理テーブルを作る。変わり方の列（change_kind。change.go）が無ければ足す。
func (db *DB) ensureMigrationTable(ctx context.Context) error {
	_, err := db.write.ExecContext(ctx, `
        CREATE TABLE IF NOT EXISTS schema_migration (
            version    INTEGER PRIMARY KEY,
            name       TEXT NOT NULL,
            checksum   TEXT NOT NULL,
            applied_at TEXT NOT NULL
        )`)
	if err != nil {
		return fmt.Errorf("マイグレーション管理テーブルを作成できません: %w", err)
	}
	var n int
	if err := db.write.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('schema_migration') WHERE name = 'change_kind'`).Scan(&n); err != nil {
		return fmt.Errorf("マイグレーション管理テーブルを確かめられません: %w", err)
	}
	if n == 0 {
		if _, err := db.write.ExecContext(ctx, `ALTER TABLE schema_migration ADD COLUMN change_kind TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("マイグレーション管理テーブルに変わり方の列を足せません: %w", err)
		}
	}
	return nil
}

// newerApplied は、このアプリに含まれない（新しい版が適用した）マイグレーションの記録と、その変わり方。
func (db *DB) newerApplied(ctx context.Context, known map[int]bool) (map[int]string, error) {
	rows, err := db.read.QueryContext(ctx, `SELECT version, change_kind FROM schema_migration`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int]string{}
	for rows.Next() {
		var v int
		var kind string
		if err := rows.Scan(&v, &kind); err != nil {
			return nil, err
		}
		if !known[v] {
			out[v] = kind
		}
	}
	return out, rows.Err()
}

// AppliedMigrations は適用済みの一覧をバージョン順で返す。
func (db *DB) AppliedMigrations(ctx context.Context) ([]AppliedMigration, error) {
	if err := db.ensureMigrationTable(ctx); err != nil {
		return nil, err
	}
	rows, err := db.read.QueryContext(ctx,
		`SELECT version, name, checksum, applied_at FROM schema_migration ORDER BY version`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var list []AppliedMigration
	for rows.Next() {
		var a AppliedMigration
		if err := rows.Scan(&a.Version, &a.Name, &a.Checksum, &a.AppliedAt); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// SchemaVersion は適用済みの最大バージョンを返す（未適用なら 0）。
func (db *DB) SchemaVersion(ctx context.Context) (int, error) {
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return 0, err
	}
	if len(applied) == 0 {
		return 0, nil
	}
	return applied[len(applied)-1].Version, nil
}

// MigrateResult はマイグレーションの実行結果。
type MigrateResult struct {
	Applied         []Migration
	AlreadyUpToDate bool
	FromVersion     int
	ToVersion       int
	// NewerCompatible は、新しい版が適用した「前の版がそのまま使える」マイグレーションの番号（この版に戻したとき。change.go）
	NewerCompatible []int
}

// Migrate は未適用のマイグレーションを順に適用する。
//
// 安全のため次を守る:
//   - 適用済みファイルのチェックサムが変わっていたら、適用せずエラーにする
//     （リリース後に SQL を書き換えてしまった事故を検出するため）
//   - 適用済みより小さい番号の未適用マイグレーションがあればエラーにする
//     （並行開発で番号が飛んだまま取り込まれた状態を検出するため）
//   - 各マイグレーションは 1 トランザクションで適用し、失敗したら巻き戻す
func (db *DB) Migrate(ctx context.Context) (MigrateResult, error) {
	return db.migrate(ctx, 0)
}

// migrate は、版 upTo まで（0 はすべて）の未適用のマイグレーションを順に適用する（upTo はマイグレーションの試験で使う）。
func (db *DB) migrate(ctx context.Context, upTo int) (MigrateResult, error) {
	var result MigrateResult

	if err := db.ensureMigrationTable(ctx); err != nil {
		return result, err
	}

	available, err := LoadMigrations()
	if err != nil {
		return result, err
	}
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return result, err
	}

	appliedByVersion := make(map[int]AppliedMigration, len(applied))
	maxApplied := 0
	for _, a := range applied {
		appliedByVersion[a.Version] = a
		if a.Version > maxApplied {
			maxApplied = a.Version
		}
	}
	result.FromVersion = maxApplied
	result.ToVersion = maxApplied

	// 1) 適用済みの改変を検出する
	for _, m := range available {
		if a, ok := appliedByVersion[m.Version]; ok && a.Checksum != m.Checksum && !commentOnlyRewrite(m.Version, a.Checksum) {
			return result, fmt.Errorf(
				"適用済みのマイグレーション %s が変更されています。\n"+
					"  適用時のチェックサム: %s\n"+
					"  現在のチェックサム  : %s\n"+
					"既に適用された SQL を書き換えると、環境ごとにスキーマが食い違います。\n"+
					"変更は取り消し、新しい番号のマイグレーションを追加してください。",
				m.FileName, shortSum(a.Checksum), shortSum(m.Checksum))
		}
	}

	// 2) 適用済みだがファイルが無いもの（新しい版が適用した）を検出する。どれも「前の版がそのまま使える」（compatible）と
	//    記録されていれば、この版で使い続ける（前の版の実行ファイルに戻しただけのとき。change.go）。ほかは止める
	availableByVersion := make(map[int]bool, len(available))
	maxKnown := 0
	for _, m := range available {
		availableByVersion[m.Version] = true
		if m.Version > maxKnown {
			maxKnown = m.Version
		}
	}
	newer, err := db.newerApplied(ctx, availableByVersion)
	if err != nil {
		return result, err
	}
	for _, a := range applied {
		if availableByVersion[a.Version] {
			continue
		}
		if newer[a.Version] != ChangeCompatible {
			return result, fmt.Errorf(
				"データベースに適用済みのマイグレーション %d (%s) が、このアプリに含まれていません。\n"+
					"データベースの方が新しい可能性があります。アプリを更新してください。",
				a.Version, a.Name)
		}
		result.NewerCompatible = append(result.NewerCompatible, a.Version)
	}
	if len(result.NewerCompatible) > 0 {
		// この版が知る版より新しい記録は、番号の飛びの確かめに使わない
		maxApplied = 0
		for _, a := range applied {
			if availableByVersion[a.Version] && a.Version > maxApplied {
				maxApplied = a.Version
			}
		}
		if maxApplied < maxKnown {
			// この版の知らない新しいマイグレーションのあとに、この版のまだ適用していないものは適用しない（順番が崩れるため）
			for _, m := range available {
				if _, ok := appliedByVersion[m.Version]; !ok {
					return result, fmt.Errorf("新しい版が適用したマイグレーションがあるため、この版のマイグレーション %s を適用できません。アプリを更新してください", m.FileName)
				}
			}
		}
	}

	// 3) 番号の飛びを検出する（適用済みより小さい未適用があれば異常）
	for _, m := range available {
		if m.Version < maxApplied {
			if _, ok := appliedByVersion[m.Version]; !ok {
				return result, fmt.Errorf(
					"マイグレーション %s は、より新しい %d が適用済みのため実行できません。\n"+
						"番号を最大値より大きい値に振り直してください。",
					m.FileName, maxApplied)
			}
		}
	}

	// 4) 未適用を順に適用する
	for _, m := range available {
		if _, ok := appliedByVersion[m.Version]; ok {
			continue
		}
		if upTo > 0 && m.Version > upTo {
			break
		}
		if err := db.applyOne(ctx, m); err != nil {
			return result, err
		}
		result.Applied = append(result.Applied, m)
		result.ToVersion = m.Version
	}

	result.AlreadyUpToDate = len(result.Applied) == 0
	return result, nil
}

// applyOne は 1 つのマイグレーションをトランザクション内で適用する。
func (db *DB) applyOne(ctx context.Context, m Migration) error {
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		for i, stmt := range splitStatements(m.SQL) {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("マイグレーション %s の %d 番目の文でエラーが発生しました: %w\n--- SQL ---\n%s",
					m.FileName, i+1, err, truncate(stmt, 400))
			}
		}
		// 変わり方（書いたものだけ。書いていなければ空＝戻すには写しが要る）も残す。前の版に戻したとき、その版が使い続けてよいかを決める
		kind := DeclaredChange(m.SQL)
		if kind != ChangeCompatible && kind != ChangeTransforming {
			kind = ""
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migration (version, name, checksum, applied_at, change_kind) VALUES (?, ?, ?, ?, ?)`,
			m.Version, m.Name, m.Checksum, timeutil.NowString(), kind)
		return err
	})
	if err != nil {
		return fmt.Errorf("マイグレーション %s を適用できませんでした: %w", m.FileName, err)
	}
	return nil
}

// splitStatements は SQL スクリプトを文単位へ分割する。
//
// ドライバによっては複数文の同時実行に対応しないため、自前で分割する。
// 対応するもの: 文字列リテラル、行コメント、ブロックコメント、
// トリガ本体の BEGIN ... END（内部のセミコロンで切らない）。
func splitStatements(script string) []string {
	var (
		out       []string
		cur       strings.Builder
		inLine    bool // -- コメント中
		inBlock   bool // /* */ コメント中
		inStr     bool // '...' 文字列中
		inIdent   bool // "..." 識別子中
		beginKeep int  // ネストした BEGIN...END の深さ
	)

	runes := []rune(script)
	flush := func() {
		s := strings.TrimSpace(cur.String())
		if s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}

	// 直前までの語を見て BEGIN / END を検出するための小さなヘルパ
	wordBefore := func(i int) string {
		j := i
		for j > 0 && isWordRune(runes[j-1]) {
			j--
		}
		return strings.ToUpper(string(runes[j:i]))
	}

	for i := 0; i < len(runes); i++ {
		c := runes[i]

		switch {
		case inLine:
			cur.WriteRune(c)
			if c == '\n' {
				inLine = false
			}
			continue
		case inBlock:
			cur.WriteRune(c)
			if c == '/' && i > 0 && runes[i-1] == '*' {
				inBlock = false
			}
			continue
		case inStr:
			cur.WriteRune(c)
			if c == '\'' {
				// '' はエスケープされた引用符
				if i+1 < len(runes) && runes[i+1] == '\'' {
					cur.WriteRune(runes[i+1])
					i++
				} else {
					inStr = false
				}
			}
			continue
		case inIdent:
			cur.WriteRune(c)
			if c == '"' {
				inIdent = false
			}
			continue
		}

		switch {
		case c == '-' && i+1 < len(runes) && runes[i+1] == '-':
			inLine = true
			cur.WriteRune(c)
		case c == '/' && i+1 < len(runes) && runes[i+1] == '*':
			inBlock = true
			cur.WriteRune(c)
		case c == '\'':
			inStr = true
			cur.WriteRune(c)
		case c == '"':
			inIdent = true
			cur.WriteRune(c)
		case c == ';':
			if beginKeep > 0 {
				// トリガ本体の中。ここでは文を切らない
				cur.WriteRune(c)
			} else {
				flush()
			}
		default:
			cur.WriteRune(c)
			if !isWordRune(c) || i == len(runes)-1 {
				continue
			}
			// 語の終端で BEGIN / END を判定する
			if i+1 >= len(runes) || !isWordRune(runes[i+1]) {
				switch wordBefore(i + 1) {
				case "BEGIN":
					// CREATE TRIGGER ... BEGIN のみを数える。
					// SQLite のスクリプト内で BEGIN TRANSACTION は使わない前提。
					beginKeep++
				case "END":
					if beginKeep > 0 {
						beginKeep--
					}
				}
			}
		}
	}
	flush()
	return out
}

func isWordRune(r rune) bool {
	return r == '_' ||
		(r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9')
}

// shortSum はチェックサムを表示用に短く切る。
// 記録が壊れていて短い場合もあるため、長さを確認してから切る。
func shortSum(s string) string {
	const n = 12
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + " …"
}
