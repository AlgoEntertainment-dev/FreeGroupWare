package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// 変わり方は SQL の先頭のコメントに書く（書いていなければ transforming として扱う）。
func TestDeclaredChange(t *testing.T) {
	for sql, want := range map[string]string{
		"-- gyomu:change=compatible\nCREATE TABLE a (id INTEGER);":     ChangeCompatible,
		"--   gyomu:change = transforming\nDROP TABLE a;":              ChangeTransforming,
		"-- 説明だけ\nCREATE TABLE a (id INTEGER);":                        "",
		"-- gyomu:change=maybe\nCREATE TABLE a (id INTEGER);":          "invalid:maybe",
		"CREATE TABLE a (x TEXT DEFAULT '-- gyomu:change=compatible')": "",
	} {
		if got := DeclaredChange(sql); got != want {
			t.Errorf("%q → %q（%q のはず）", sql, got, want)
		}
	}
	if got := (Migration{SQL: "DROP TABLE a;"}).Change(); got != ChangeTransforming {
		t.Errorf("書いていないマイグレーション: %q", got)
	}
}

// 手がかり: 足すだけ（新しい表・既定の値のある列・一意でない索引・決まった行）なら compatible。trigger・一意の索引・消す・書き換えは transforming。
func TestDetectChange(t *testing.T) {
	for sql, want := range map[string]string{
		"CREATE TABLE memo (id INTEGER PRIMARY KEY, body TEXT NOT NULL DEFAULT '');\nCREATE INDEX ix_memo_body ON memo(body);": ChangeCompatible,
		"ALTER TABLE memo ADD COLUMN tag TEXT;":                                                ChangeCompatible,
		"ALTER TABLE memo ADD COLUMN tag TEXT NOT NULL DEFAULT 'x';":                           ChangeCompatible,
		"INSERT OR IGNORE INTO app_setting (key, value, updated_at) VALUES ('a', 'b', 'c');":   ChangeCompatible,
		"ALTER TABLE memo ADD COLUMN tag TEXT NOT NULL;":                                       ChangeTransforming,
		"ALTER TABLE memo ADD COLUMN owner INTEGER REFERENCES app_user(id);":                   ChangeTransforming,
		"CREATE UNIQUE INDEX ux_memo ON memo(body);":                                           ChangeTransforming,
		"CREATE TRIGGER t AFTER INSERT ON memo BEGIN INSERT INTO q (id) VALUES (NEW.id); END;": ChangeTransforming,
		"DROP TABLE memo;":                             ChangeTransforming,
		"UPDATE memo SET body = '';":                   ChangeTransforming,
		"ALTER TABLE memo RENAME COLUMN body TO text;": ChangeTransforming,
		"INSERT INTO memo (id) SELECT id FROM other;":  ChangeTransforming,
		"CREATE TABLE copy AS SELECT * FROM memo;":     ChangeTransforming,
	} {
		if got := DetectChange(sql); got != want {
			t.Errorf("%q → %q（%q のはず）", sql, got, want)
		}
	}
	// 前からのマイグレーションの例: 0030 は列を消す（transforming）、0038 は trigger を足す（前の版の書き込みにも動くため transforming）
	list, err := LoadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		switch m.Version {
		case 30, 38:
			if got := DetectChange(m.SQL); got != ChangeTransforming {
				t.Errorf("%s: %q（transforming のはず）", m.FileName, got)
			}
		}
	}
}

// 0042 からのマイグレーションは、変わり方を書く。compatible と書いたものは、手がかりも compatible であること（書き誤りを見つける）。
func TestNewMigrationsDeclareChangeKind(t *testing.T) {
	list, err := LoadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		d := DeclaredChange(m.SQL)
		if strings.HasPrefix(d, "invalid:") {
			t.Errorf("%s: 変わり方の書き方が正しくありません（%s）", m.FileName, d)
		}
		if m.Version < FirstDeclaredMigration {
			continue
		}
		if d == "" {
			t.Errorf("%s: 先頭に「-- gyomu:change=compatible」か「-- gyomu:change=transforming」を書いてください", m.FileName)
		}
		if d == ChangeCompatible && DetectChange(m.SQL) != ChangeCompatible {
			t.Errorf("%s: compatible と書いてありますが、足すだけの文ではありません（trigger・一意の索引・書き換えなど）", m.FileName)
		}
	}
}

// 前の版に戻したとき、新しい版が適用したマイグレーションが、どれも compatible と記録されていれば使い続ける。
// 書いていない・transforming のものがあれば、これまでどおり止める（写しに戻す）。
func TestMigrateToleratesNewerCompatibleOnly(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		kind string
		ok   bool
	}{{ChangeCompatible, true}, {ChangeTransforming, false}, {"", false}} {
		db, err := Open(filepath.Join(t.TempDir(), "t.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().ExecContext(ctx, `INSERT INTO schema_migration (version, name, checksum, applied_at, change_kind) VALUES (9999, 'newer', 'x', 'now', ?)`, c.kind); err != nil {
			t.Fatal(err)
		}
		res, err := db.Migrate(ctx)
		if c.ok && (err != nil || len(res.NewerCompatible) != 1 || res.NewerCompatible[0] != 9999) {
			t.Errorf("%q: %+v %v", c.kind, res, err)
		}
		if !c.ok && (err == nil || !strings.Contains(err.Error(), "含まれていません")) {
			t.Errorf("%q: 止めませんでした: %v", c.kind, err)
		}
		_ = db.Close()
	}
}

// 変わり方の列は、前の版で作ったデータベースにも足す。適用したマイグレーションは、書いた変わり方を残す（書いていなければ空）。
func TestChangeKindColumnIsAddedAndRecorded(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// 前の版の形の管理テーブル（変わり方の列が無い）
	if _, err := db.Write().ExecContext(ctx, `CREATE TABLE schema_migration (version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// 前からのマイグレーション（FirstDeclaredMigration より前）は、変わり方を書いていないので空。そこからあとは、書いた変わり方を残す
	var blank, total int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*), SUM(change_kind = '') FROM schema_migration WHERE version < ?`,
		FirstDeclaredMigration).Scan(&total, &blank); err != nil {
		t.Fatal(err)
	}
	if total == 0 || blank != total {
		t.Errorf("前からのマイグレーションの変わり方: %d 件のうち空 %d 件（すべて空のはず）", total, blank)
	}
	list, err := LoadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if m.Version < FirstDeclaredMigration {
			continue
		}
		var got string
		if err := db.Read().QueryRowContext(ctx, `SELECT change_kind FROM schema_migration WHERE version = ?`, m.Version).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := DeclaredChange(m.SQL); got != want {
			t.Errorf("%s の変わり方の記録: %q（%q のはず）", m.FileName, got, want)
		}
	}
	if err := db.applyOne(ctx, Migration{Version: 9998, Name: "memo", FileName: "9998_memo.sql", Checksum: "x",
		SQL: "-- gyomu:change=compatible\nCREATE TABLE memo_t (id INTEGER PRIMARY KEY);"}); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := db.Read().QueryRowContext(ctx, `SELECT change_kind FROM schema_migration WHERE version = 9998`).Scan(&kind); err != nil || kind != ChangeCompatible {
		t.Errorf("書いた変わり方: %q %v", kind, err)
	}
}
