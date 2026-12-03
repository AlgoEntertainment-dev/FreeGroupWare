package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"gyomu/app/internal/store"
)

// 消した行の中身を空いたページに残しにくくする（secure_delete=FAST）を、書き込みと読み取りの両方の接続で使う。
func TestSecureDeleteIsOnForBothPools(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "secure.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	w, r, err := db.SecureDeleteMode(context.Background())
	if err != nil || w != 2 || r != 2 {
		t.Fatalf("secure_delete: 書き込み %d・読み取り %d（2 = FAST のはず）: %v", w, r, err)
	}
}
