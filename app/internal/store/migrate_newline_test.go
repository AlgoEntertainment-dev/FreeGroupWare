package store

import (
	"crypto/sha256"
	"testing"
)

// Windows で取り出したときに改行が CRLF になっても、マイグレーションのチェックサムが変わらないこと。
func TestMigrationChecksumIgnoresCRLF(t *testing.T) {
	lf := []byte("CREATE TABLE a (\n    id INTEGER\n);\n")
	crlf := []byte("CREATE TABLE a (\r\n    id INTEGER\r\n);\r\n")
	if sha256.Sum256(normalizeNewlines(lf)) != sha256.Sum256(normalizeNewlines(crlf)) {
		t.Fatal("改行の違いでチェックサムが変わります")
	}
	if string(normalizeNewlines(lf)) != string(lf) {
		t.Fatal("LF の中身が変わってしまいます（既存の DB のチェックサムと合わなくなる）")
	}
}
