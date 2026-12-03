// Package storagequota は、置いたファイルの記録（stored_file）・使用量（storage_usage）と照らし合わせを担う。
// ファイルの実体は filestore（この PC の業務データの場所のフォルダ）に置く。
//
//   - 受け取る前（Admit）: 置き場が組み立てられているか
//   - 置く（Keep）: 検査を通ったファイルを、種類・年月・ファイル ID の名前で置く
//   - 登録と同じトランザクション（Kept.Commit）: stored_file を書き、使用量を足す
//   - 完全に消す（Purge）: 記録に完全に消した日時を入れ、使用量を減らす（同じトランザクション）。実体は確定のあとに消す
//   - 受け取る（Locate）: 記録が、同じ種類・同じ保存名のものかを確かめてから鍵を返す
//   - 照らし合わせ（Reconcile）: 置き場の一覧と記録を比べ、合わないもの（片方にしか無い・大きさが違う）を報告する（自動では消さない）
//
// 種類（category）は文字列で決める（attachments・shared-documents・mail-attachments。ほかの種類も、置き場の種類と
// 同じ名前を足すだけで同じ仕組みを使える）。
package storagequota

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ファイルの種類（置き場の鍵の種類の部分。種類ごとのフォルダ）。
const (
	CategoryAttachments     = "attachments"
	CategorySharedDocuments = "shared-documents"
	// CategoryMailAttachments は社内メールの添付（業務データの場所の mail-attachments）
	CategoryMailAttachments = "mail-attachments"
)

// 持ち主の種類（stored_file.owner_kind）。
const (
	OwnerAttachment      = "attachment"
	OwnerDocumentVersion = "document_version"
	// OwnerMailAttachment は社内メールの添付（mail_attachment.id）
	OwnerMailAttachment = "mail_attachment"
	// OwnerElectronicTransaction は電子取引データの元ファイルの版（electronic_transaction_file.id）。
	// 置き場の種類は共有資料と同じ（CategorySharedDocuments）
	OwnerElectronicTransaction = "etrans_file"
)

// LocalTenant は、記録（stored_file・storage_usage）の会社の列（tenant_id）に入れる値。この PC の会社は 1 つだけ。
const LocalTenant = "local"

// Owner は、ファイルの持ち主（添付・共有資料の版など）。
type Owner struct {
	Kind string
	ID   int64
}

// UnavailableError は、置き場を使えないため受け付けないこと（503 file_storage_unavailable）。Reason は管理者向け。
type UnavailableError struct {
	Reason string
	Err    error
}

func (e *UnavailableError) Error() string {
	return "ファイルの置き場を使えないため、ファイルを受け付けませんでした"
}
func (e *UnavailableError) Unwrap() error { return e.Err }

// Options は Service の設定。
type Options struct {
	// DB は記録（stored_file・storage_usage）を書く先。nil なら記録を読まない（前の版の置き方のファイルとして扱う）
	DB *store.DB
	// Store はファイルの実体の置き場
	Store filestore.Store
	// Now は、保存名の年月を決める時刻（nil なら timeutil.Now）
	Now func() time.Time
}

// Service は、置いたファイルの記録・使用量を扱う。
type Service struct {
	db  *store.DB
	st  filestore.Store
	now func() time.Time
}

// New は Service を作る。
func New(o Options) *Service {
	s := &Service{db: o.DB, st: o.Store, now: o.Now}
	if s.now == nil {
		s.now = timeutil.Now
	}
	return s
}

// NewLocal は、ローカルの置き場（種類 → フォルダ）で Service を作る。
func NewLocal(db *store.DB, roots map[string]string) (*Service, error) {
	st, err := filestore.NewLocal(roots)
	if err != nil {
		return nil, err
	}
	return New(Options{DB: db, Store: st}), nil
}

// Store は、ファイルの実体の置き場を返す。
func (s *Service) Store() filestore.Store { return s.st }

// ready は、置き場が組み立てられているかを確かめる。
func (s *Service) ready() error {
	if s.st == nil {
		return &UnavailableError{Reason: "ファイルの置き場が組み立てられていません。"}
	}
	return nil
}

// Admit は、ファイルを受け取る前に、置き場を使えるかを確かめる（sizeHint は使わない。呼ぶ側の形を保つための引数）。
func (s *Service) Admit(_ context.Context, _ int64) error { return s.ready() }

// KeepInput は、置くときの指定。
type KeepInput struct {
	// Category は種類（CategoryAttachments など）
	Category string
	// ContentType は、中身を確かめた形式の Content-Type
	ContentType string
	// Now は、保存名の年月（日本時間）を決める時刻（ゼロなら今）
	Now time.Time
}

// Kept は、置いたが、まだ登録を確定していないファイル。登録のトランザクションで Commit し、登録できなければ Abandon する。
type Kept struct {
	FileID      string
	StoredName  string
	Key         string
	Category    string
	ContentType string
	SHA256      string
	Size        int64

	svc       *Service
	committed bool
}

// Keep は、検査を通ったファイルを置く（置けなかったときも、隔離の場所には何も残さない）。
// 保存名は {年月}/{ファイル ID}{拡張子}。
func (s *Service) Keep(ctx context.Context, f *filescan.File, in KeepInput) (*Kept, error) {
	if err := s.ready(); err != nil {
		f.Discard()
		return nil, err
	}
	now := in.Now
	if now.IsZero() {
		now = s.now()
	}
	stored := now.In(timeutil.JST).Format("200601") + "/" + f.ID + f.Ext
	key, err := filestore.LocalKey(in.Category, stored)
	if err != nil {
		f.Discard()
		return nil, err
	}
	if err := f.StoreTo(ctx, s.st, key, in.ContentType); err != nil {
		return nil, err
	}
	return &Kept{FileID: f.ID, StoredName: stored, Key: key, Category: in.Category, ContentType: in.ContentType, SHA256: f.SHA256,
		Size: f.Size, svc: s}, nil
}

// FileIDFromStoredName は、保存名（{年月}/{ファイル ID}{拡張子}）からファイル ID を取り出す
// （いちばん後ろの / より後ろから、最後の . から後ろを除いたもの。マイグレーション 0040 の写しと同じ決まり）。
func FileIDFromStoredName(stored string) string {
	base := stored[strings.LastIndex(stored, "/")+1:]
	if i := strings.LastIndex(base, "."); i > 0 {
		return base[:i]
	}
	return base
}

// Commit は、登録と同じトランザクションで、置いたファイルの記録を書き、使用量を足す（書けなければ呼ぶ側はトランザクションを
// 巻き戻し、Abandon する）。k が nil なら何もしない。
func (k *Kept) Commit(ctx context.Context, tx *sql.Tx, owner Owner, originalName string, createdBy *int64) error {
	if k == nil {
		return nil
	}
	err := k.svc.record(ctx, tx, storedRecord{fileID: k.FileID, category: k.Category, stored: k.StoredName, key: k.Key,
		name: originalName, mime: k.ContentType, size: k.Size, sha: k.SHA256, createdBy: createdBy, owner: owner})
	if err != nil {
		return err
	}
	store.OnCommit(tx, func() { k.committed = true })
	return nil
}

// Abandon は、登録しなかったファイルを置き場から消す（確定したものは消さない）。k が nil なら何もしない。
func (k *Kept) Abandon(ctx context.Context) {
	if k == nil || k.committed {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := k.svc.st.Delete(ctx, k.Key); err != nil {
		slog.Warn("登録しなかったファイルを置き場から消せませんでした（照らし合わせで見つかります）", "store", k.svc.st.Kind(), "error", err)
	}
}

type storedRecord struct {
	fileID, category, stored, key, name, mime, sha string
	size                                           int64
	createdBy                                      *int64
	owner                                          Owner
}

// record は、stored_file を書き、使用量を足す。
func (s *Service) record(ctx context.Context, tx *sql.Tx, r storedRecord) error {
	now := timeutil.NowString()
	if r.mime == "" {
		r.mime = "application/octet-stream"
	}
	if _, err := tx.ExecContext(ctx, `
        INSERT INTO stored_file (tenant_id, file_id, category, stored_name, storage_key, original_filename, mime_type, size_bytes,
                                 sha256, created_at, created_by, owner_kind, owner_id)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		LocalTenant, r.fileID, r.category, r.stored, r.key, r.name, r.mime, r.size, r.sha, now, r.createdBy, r.owner.Kind, r.owner.ID); err != nil {
		return fmt.Errorf("置いたファイルの記録を書けません: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
        INSERT INTO storage_usage (tenant_id, used_bytes, notified_percent, updated_at) VALUES (?, 0, 0, ?)
        ON CONFLICT (tenant_id) DO NOTHING`, LocalTenant, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE storage_usage SET used_bytes = used_bytes + ?, updated_at = ? WHERE tenant_id = ?`,
		r.size, now, LocalTenant)
	return err
}

// ErrRecorded は、記録のある（登録済みの）ファイルを Remove で消そうとしたこと（消さない）。
var ErrRecorded = errors.New("登録済みのファイルは、ここでは消しません")

// Remove は、まだ登録していない（記録の無い）ファイルを置き場から消す（登録できなかった共有資料の片付け）。
// 記録のあるファイルは消さない（ErrRecorded。完全に消すのは Purge）。
func (s *Service) Remove(ctx context.Context, category, stored string) error {
	if err := s.ready(); err != nil {
		return err
	}
	key, err := filestore.LocalKey(category, stored)
	if err != nil {
		return err
	}
	if s.db != nil {
		var n int
		if err := s.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM stored_file WHERE storage_key = ? AND purged_at IS NULL`, key).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrRecorded
		}
	}
	return s.st.Delete(ctx, key)
}

// Located は、受け取りに使う置き場の鍵と記録。
type Located struct {
	Key      string
	Size     int64
	MimeType string
	// Legacy は、記録の無い前の版の置き方のファイル（これまでどおり保存名から場所を決める）
	Legacy bool
}

// Locate は、種類と保存名（DB の添付・版の値）から、置き場の鍵を返す。記録が、同じ種類・同じ保存名で、
// 完全に消していないものであることを確かめる。ほかの種類の記録しか無い・鍵が合わないときは filestore.ErrNotFound。
// 記録が無いときは Legacy（前の版のファイル）。
func (s *Service) Locate(ctx context.Context, category, stored string) (Located, error) {
	if s.db == nil {
		return Located{Legacy: true}, nil
	}
	fileID := FileIDFromStoredName(stored)
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT tenant_id, category, stored_name, storage_key, size_bytes, mime_type, purged_at IS NOT NULL
        FROM stored_file WHERE file_id = ?`, fileID)
	if err != nil {
		return Located{}, err
	}
	defer func() { _ = rows.Close() }()
	type row struct {
		tenant, category, stored, key, mime string
		size                                int64
		purged                              bool
	}
	var mine *row
	other := false
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.tenant, &r.category, &r.stored, &r.key, &r.size, &r.mime, &r.purged); err != nil {
			return Located{}, err
		}
		if r.tenant == LocalTenant && r.category == category && r.stored == stored {
			rr := r
			mine = &rr
		} else {
			other = true
		}
	}
	if err := rows.Err(); err != nil {
		return Located{}, err
	}
	switch {
	case mine != nil:
		if mine.purged {
			return Located{}, filestore.ErrNotFound
		}
		want, err := filestore.LocalKey(category, stored)
		if err != nil || mine.key != want {
			slog.Warn("ファイルの記録の鍵が、種類・保存名と合わないため使いません", "category", category, "file_id", fileID)
			return Located{}, filestore.ErrNotFound
		}
		return Located{Key: mine.key, Size: mine.size, MimeType: mine.mime}, nil
	case other:
		slog.Warn("ほかの種類のファイルの記録は使いません", "category", category, "file_id", fileID)
		return Located{}, filestore.ErrNotFound
	}
	return Located{Legacy: true}, nil
}

// MarkDeleted は、持ち主を消した（論理）ことを記録に写す（実体と使用量はそのまま。登録の削除と同じトランザクション q）。
func (s *Service) MarkDeleted(ctx context.Context, q store.Queryer, owner Owner) error {
	_, err := q.ExecContext(ctx, `UPDATE stored_file SET deleted_at = ? WHERE owner_kind = ? AND owner_id = ? AND deleted_at IS NULL`,
		timeutil.NowString(), owner.Kind, owner.ID)
	return err
}

// Purge は、持ち主のファイルを完全に消す（記録に完全に消した日時を入れ、使用量を減らす。tx は呼ぶ側と同じトランザクション）。
// 実体は確定したあとに置き場から消す（消せなければ記録に残し、照らし合わせで「記録の無いファイル」として見つかる）。
// 同じファイルをほかの持ち主（過去の版から戻した共有資料の版など）が使っていないかは、呼ぶ側が確かめる。
// 消したら true（記録が無い・消し済みなら false）。
func (s *Service) Purge(ctx context.Context, tx *sql.Tx, owner Owner) (bool, error) {
	var tenant, fileID, key string
	var size int64
	err := tx.QueryRowContext(ctx, `
        SELECT tenant_id, file_id, storage_key, size_bytes FROM stored_file
        WHERE owner_kind = ? AND owner_id = ? AND purged_at IS NULL`, owner.Kind, owner.ID).Scan(&tenant, &fileID, &key, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := timeutil.NowString()
	if _, err := tx.ExecContext(ctx, `
        UPDATE stored_file SET purged_at = ?, deleted_at = COALESCE(deleted_at, ?)
        WHERE tenant_id = ? AND file_id = ? AND purged_at IS NULL`, now, now, tenant, fileID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
        UPDATE storage_usage SET used_bytes = MAX(used_bytes - ?, 0), updated_at = ? WHERE tenant_id = ?`, size, now, tenant); err != nil {
		return false, err
	}
	store.OnCommit(tx, func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := s.st.Delete(dctx, key); err != nil {
			slog.Warn("完全に消したファイルの実体を、置き場から消せませんでした（照らし合わせで見つかります）", "store", s.st.Kind(), "error", err)
		}
	})
	return true, nil
}

// Usage は、管理者に見せる使用量。
type Usage struct {
	UsedBytes int64  `json:"used_bytes"`
	FileCount int64  `json:"file_count"`
	StoreKind string `json:"store_kind"`
}

// Usage は、置いたファイルの使用量と数を返す。
func (s *Service) Usage(ctx context.Context) (Usage, error) {
	var u Usage
	if s.st != nil {
		u.StoreKind = s.st.Kind()
	}
	if s.db == nil {
		return u, nil
	}
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT COALESCE((SELECT used_bytes FROM storage_usage WHERE tenant_id = ?), 0),
               (SELECT COUNT(*) FROM stored_file WHERE tenant_id = ? AND purged_at IS NULL)`, LocalTenant, LocalTenant).
		Scan(&u.UsedBytes, &u.FileCount)
	return u, err
}

// HumanBytes は、大きさを 10 進（1 GB = 10^9 バイト）で「50 GB」「1.5 TB」の形にする。
func HumanBytes(n int64) string {
	units := []struct {
		size int64
		name string
	}{{1_000_000_000_000, "TB"}, {1_000_000_000, "GB"}, {1_000_000, "MB"}, {1_000, "KB"}}
	for _, u := range units {
		if n >= u.size {
			v := float64(n) / float64(u.size)
			if v == math.Trunc(v) || v >= 100 {
				return strconv.FormatFloat(math.Round(v), 'f', -1, 64) + " " + u.name
			}
			return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) + " " + u.name
		}
	}
	return strconv.FormatInt(n, 10) + " バイト"
}
