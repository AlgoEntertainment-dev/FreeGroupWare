// Package attach は添付ファイルの保存・取得・削除を担う。
//
// 安全上の要点
//   - 受け取りは、受け取りの共通の口（filescan）を通す: 隔離の場所に置いて、名前（二重の拡張子・見えない書式の文字）・大きさ・
//     拡張子と中身の形式（先頭の印・Office の中の構成・マクロ・暗号化・圧縮ファイルの中・PDF の中の仕掛け）を確かめ、
//     ウイルスの検査器で検査して、安全と分かったものだけを保存先へ移す。検査できないときは受け付けない
//   - 保存名はランダムに生成し、利用者が付けたファイル名をパスに使わない
//   - 置き場（storagequota・filestore）: 添付のフォルダ。
//     置く前に容量の上限を確かめ、登録と同じトランザクションで置いたファイルの記録と使用量を書く
//   - 受け付ける形式は許可リスト（設定）で決める。実行ファイル・スクリプト・HTML・マクロ付き・中身を確かめられない形式は、
//     設定で許しても受け付けない。古い Office（.xls・.doc）と ZIP は、管理者が設定で明示したときだけ（そのときも検査は省かない）
//   - 取得時は必ず添付として返す（ブラウザで開かせない）。
//     HTML や SVG を画面内で実行させないため
//   - 誰が見てよいかは、添付先の種別ごとに必要権限を定義して判定する。置き場の記録は、いまの会社のものだけを使う
package attach

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

var (
	// ErrUnknownOwner は添付先の種別が未知であることを表す。
	ErrUnknownOwner = errors.New("添付できる場所ではありません")
	// ErrDuplicate は、同じ添付先に同じ名前・同じ中身のファイルがすでにあることを表す
	// （通信が不安定なときの登録のあとに、届いていないと思って同じファイルを選び直しても二重に登録しない）。
	ErrDuplicate = errors.New("同じ名前・同じ中身のファイルが、すでに登録されています")
)

// OwnerKind は「何に添付するか」の定義。
//
// 添付先ごとに必要な権限を宣言しておくことで、
// 添付ファイル経由で本体データの権限を回避できないようにする。
type OwnerKind struct {
	Type string
	// Label は画面に出す日本語名。
	Label string
	// Module が無効なら添付も使えない。空なら常に有効。
	Module string
	// ReadPermission は閲覧・ダウンロードに必要な権限。
	ReadPermission string
	// WritePermission は追加・削除に必要な権限。
	WritePermission string
}

// ownerKinds は添付できる場所の一覧。
// Phase 2 以降でモジュールを追加するときは、ここに足す。
var ownerKinds = map[string]OwnerKind{
	"employee": {
		Type: "employee", Label: "社員", Module: modules.Employee,
		ReadPermission: rbac.PermEmployeeRead, WritePermission: rbac.PermEmployeeUpdate,
	},
	"company": {
		Type: "company", Label: "会社情報", Module: "",
		ReadPermission: rbac.PermCompanyRead, WritePermission: rbac.PermCompanyUpdate,
	},
	"approval_request": {
		Type: "approval_request", Label: "申請", Module: "",
		ReadPermission: rbac.PermApprovalRead, WritePermission: rbac.PermApprovalSubmit,
	},

	// --- Phase 2: 販売 ---
	// 添付先ごとに「本体データの権限」を要求することで、
	// 添付ファイル経由で本体の権限を回避できないようにする。
	"customer": {
		Type: "customer", Label: "顧客", Module: modules.Customer,
		ReadPermission: rbac.PermCustomerRead, WritePermission: rbac.PermCustomerUpdate,
	},
	"quote": {
		Type: "quote", Label: "見積", Module: modules.Quote,
		ReadPermission: rbac.PermQuoteRead, WritePermission: rbac.PermQuoteUpdate,
	},
	"sales_order": {
		Type: "sales_order", Label: "受注", Module: modules.Order,
		ReadPermission: rbac.PermOrderRead, WritePermission: rbac.PermOrderUpdate,
	},
	"delivery": {
		Type: "delivery", Label: "納品", Module: modules.Delivery,
		ReadPermission: rbac.PermDeliveryRead, WritePermission: rbac.PermDeliveryCreate,
	},
	"invoice": {
		Type: "invoice", Label: "請求", Module: modules.Invoice,
		ReadPermission: rbac.PermInvoiceRead, WritePermission: rbac.PermInvoiceCreate,
	},
}

// Kind は添付先の定義を返す。
func Kind(ownerType string) (OwnerKind, bool) {
	k, ok := ownerKinds[ownerType]
	return k, ok
}

// RegisterKind は添付先を追加する。
// 各モジュールの初期化から呼ぶことで、モジュールを増やしても
// この package を書き換えずに済む。
func RegisterKind(k OwnerKind) {
	ownerKinds[k.Type] = k
}

// Attachment は添付ファイル 1 件。
type Attachment struct {
	ID           int64  `json:"id"`
	OwnerType    string `json:"owner_type"`
	OwnerID      int64  `json:"owner_id"`
	OriginalName string `json:"original_name"`
	Ext          string `json:"ext"`
	SizeBytes    int64  `json:"size_bytes"`
	ContentType  string `json:"content_type"`
	SHA256       string `json:"sha256"`
	// Format は中身を確かめた実際の形式（検査を始める前に登録したものは空）
	Format       string `json:"format"`
	UploadedBy   *int64 `json:"uploaded_by"`
	UploaderName string `json:"uploader_name"`
	UploadedAt   string `json:"uploaded_at"`

	// storedName は保存名（添付の置き場の中の {年月}/{ファイル ID}{拡張子}）。外部へは公開しない。
	storedName string
}

// Manager は添付ファイルを扱う。
type Manager struct {
	db         *store.DB
	dir        string
	maxBytes   int64
	policy     filescan.Policy
	ignoredExt []string
	intake     *filescan.Intake
	files      *storagequota.Service
}

// Options は Manager の設定。
type Options struct {
	DB       *store.DB
	Dir      string
	MaxBytes int64
	// AllowedExt は受け付ける拡張子（設定）。危険な形式・中身を確かめられない形式は、ここにあっても受け付けない
	AllowedExt []string
	// Intake は受け取りの共通の口（nil なら、検査を省かずに、どのファイルも受け付けない）
	Intake *filescan.Intake
	// Files は置き場（記録・使用量・容量の上限）。nil なら Dir のフォルダに置く（ローカル版と同じ。上限なし）
	Files *storagequota.Service
}

// NewManager を作る。
func NewManager(o Options) *Manager {
	if o.MaxBytes <= 0 {
		o.MaxBytes = 20 * 1024 * 1024
	}
	policy, ignored := filescan.NewPolicy(o.AllowedExt)
	files := o.Files
	if files == nil && o.Dir != "" {
		files, _ = storagequota.NewLocal(o.DB, map[string]string{storagequota.CategoryAttachments: o.Dir})
	}
	return &Manager{db: o.DB, dir: o.Dir, maxBytes: o.MaxBytes, policy: policy, ignoredExt: ignored, intake: o.Intake, files: files}
}

// MaxBytes は上限を返す（画面の案内に使う）。
func (m *Manager) MaxBytes() int64 { return m.maxBytes }

// AllowedExt は受け付ける拡張子を返す（画面の案内に使う）。
func (m *Manager) AllowedExt() []string { return m.policy.AllowedExts() }

// IgnoredExt は、設定の許可リストにあっても受け付けない拡張子を返す（危険な形式・中身を確かめられない形式。管理者への案内に使う）。
func (m *Manager) IgnoredExt() []string { return append([]string{}, m.ignoredExt...) }

// SaveInput は保存の入力。
type SaveInput struct {
	OwnerType    string
	OwnerID      int64
	OriginalName string
	Reader       io.Reader
	UploadedBy   int64
	// RequestKey は登録の送信の識別子（押し直しで同じファイルを二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
	// Actor は送った人（検査の記録に残す）
	Actor filescan.Actor
}

// Save は添付ファイルを受け取って確かめ、安全と分かったものだけを保存する。
//
// 受け取りは、受け取りの共通の口（filescan.Intake）に任せる（容量の超過は読み込みながら検出し、先にすべてをメモリへ載せない）。
// 同じ送信の識別子（RequestKey）で登録済みなら、ファイルを受け取り直さずに前に登録したものを返す。
// 置き場を使えない・容量の上限に達しているときは、中身を受け取る前に断る
// （*storagequota.UnavailableError・*storagequota.QuotaError）。
func (m *Manager) Save(ctx context.Context, in SaveInput) (*Attachment, error) {
	if _, ok := ownerKinds[in.OwnerType]; !ok {
		return nil, ErrUnknownOwner
	}

	// 押し直し（時間切れのあとなど）で、すでに登録済みなら先に返す（大きなファイルを受け取り直さない・検査し直さない）
	if rid, found, err := biz.PeekRequestKey(ctx, m.db.Read(), in.RequestKey, requestKeyType, in.UploadedBy); err != nil {
		return nil, err
	} else if found {
		return m.Get(ctx, rid)
	}
	if m.intake == nil {
		return nil, &filescan.ScanError{Verdict: filescan.VerdictUnavailable, Detail: "受け取りの口が組み立てられていません"}
	}
	if m.files == nil {
		return nil, &storagequota.UnavailableError{Reason: "添付ファイルの置き場が組み立てられていません。"}
	}
	// 置き場を使えるか・容量が 100% に達していないかを、中身を受け取る前に確かめる
	if err := m.files.Admit(ctx, 0); err != nil {
		return nil, err
	}

	// 隔離の場所に置いて、名前・大きさ・形式を確かめ、ウイルスの検査をする（安全なものだけが返る）
	file, err := m.intake.Receive(ctx, filescan.Request{Name: in.OriginalName, Body: in.Reader, MaxBytes: m.maxBytes,
		Policy: m.policy, Channel: filescan.ChannelAttachment, Actor: in.Actor})
	if err != nil {
		return nil, err
	}

	// 置く: ローカルは <dir>/<年月>/<ファイル ID><拡張子>（1 つのフォルダにファイルが集中しないよう年月で分ける）。容量の上限を超えるなら置かない
	kept, err := m.files.Keep(ctx, file, storagequota.KeepInput{Category: storagequota.CategoryAttachments,
		ContentType: contentTypeFor(file.Ext), Now: timeutil.Now()})
	if err != nil {
		return nil, err
	}

	att := &Attachment{
		OwnerType:    in.OwnerType,
		OwnerID:      in.OwnerID,
		OriginalName: file.Name,
		Ext:          file.Ext,
		SizeBytes:    file.Size,
		ContentType:  contentTypeFor(file.Ext),
		SHA256:       file.SHA256,
		Format:       file.Format.Key,
		UploadedBy:   &in.UploadedBy,
		UploadedAt:   timeutil.NowString(),
		storedName:   kept.StoredName,
	}

	// 登録と送信の識別子の控えは同じトランザクションで行う（同じ識別子が同時に届いても 1 件だけ）
	replay := false
	err = m.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, requestKeyType, in.UploadedBy)
		if err != nil || found {
			att.ID, replay = rid, found
			return err
		}
		// 同じ添付先に、同じ名前・同じ中身のファイルがすでにあれば登録しない。送信の識別子は、保存できたら次の送信のために
		// 新しくなるため、遅れて届いた登録のあとに同じファイルを選び直すと、識別子だけでは二重の登録を止められない
		// （全体の不安定な回線の試験で発見）。消したファイル（一覧に出ないもの）は数えない
		var dup int64
		switch err := tx.QueryRowContext(ctx, `
            SELECT id FROM attachment
            WHERE owner_type = ? AND owner_id = ? AND original_name = ? AND sha256 = ? AND deleted_at IS NULL
            LIMIT 1`, att.OwnerType, att.OwnerID, att.OriginalName, att.SHA256).Scan(&dup); {
		case err == nil:
			return fmt.Errorf("%w（「%s」）", ErrDuplicate, att.OriginalName)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO attachment
                (owner_type, owner_id, original_name, stored_name, ext, size_bytes,
                 content_type, sha256, format, uploaded_by, uploaded_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			att.OwnerType, att.OwnerID, att.OriginalName, att.storedName, att.Ext,
			att.SizeBytes, att.ContentType, att.SHA256, att.Format, att.UploadedBy, att.UploadedAt)
		if err != nil {
			return fmt.Errorf("添付ファイルを登録できません: %w", err)
		}
		if att.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		// 検査の記録（file_scan）に、登録した添付を書き足す（1 つの検査の結果は、1 つの登録にだけ使える）
		if err := filescan.Link(ctx, tx, file.ScanID, "attachment", att.ID); err != nil {
			return err
		}
		// 置いたファイルの記録と使用量（上限を超えるなら断って巻き戻す）
		if err := kept.Commit(ctx, tx, storagequota.Owner{Kind: storagequota.OwnerAttachment, ID: att.ID}, att.OriginalName, att.UploadedBy); err != nil {
			return err
		}
		return biz.SaveRequestKey(ctx, tx, in.RequestKey, requestKeyType, att.ID, in.UploadedBy)
	})
	if err != nil {
		kept.Abandon(ctx)
		return nil, err
	}
	if replay {
		// 同時に届いた同じ送信の、先に登録された方を返す（こちらで置いたファイルは使わない）
		kept.Abandon(ctx)
		return m.Get(ctx, att.ID)
	}
	return att, nil
}

// requestKeyType は、添付ファイルの登録の送信の識別子の種類。
const requestKeyType = "attachment"

// List は添付先に紐づく一覧を返す。
func (m *Manager) List(ctx context.Context, ownerType string, ownerID int64) ([]Attachment, error) {
	rows, err := m.db.Read().QueryContext(ctx, `
        SELECT a.id, a.owner_type, a.owner_id, a.original_name, a.stored_name, a.ext,
               a.size_bytes, a.content_type, a.sha256, a.format, a.uploaded_by,
               COALESCE(u.display_name, ''), a.uploaded_at
        FROM attachment a
        LEFT JOIN app_user u ON u.id = a.uploaded_by
        WHERE a.owner_type = ? AND a.owner_id = ? AND a.deleted_at IS NULL
        ORDER BY a.uploaded_at DESC, a.id DESC`, ownerType, ownerID)
	if err != nil {
		return nil, fmt.Errorf("添付ファイルを取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	list := []Attachment{}
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.ID, &a.OwnerType, &a.OwnerID, &a.OriginalName, &a.storedName,
			&a.Ext, &a.SizeBytes, &a.ContentType, &a.SHA256, &a.Format, &a.UploadedBy,
			&a.UploaderName, &a.UploadedAt); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// Get は 1 件を取得する。
func (m *Manager) Get(ctx context.Context, id int64) (*Attachment, error) {
	var a Attachment
	err := m.db.Read().QueryRowContext(ctx, `
        SELECT a.id, a.owner_type, a.owner_id, a.original_name, a.stored_name, a.ext,
               a.size_bytes, a.content_type, a.sha256, a.format, a.uploaded_by,
               COALESCE(u.display_name, ''), a.uploaded_at
        FROM attachment a
        LEFT JOIN app_user u ON u.id = a.uploaded_by
        WHERE a.id = ? AND a.deleted_at IS NULL`, id).
		Scan(&a.ID, &a.OwnerType, &a.OwnerID, &a.OriginalName, &a.storedName, &a.Ext,
			&a.SizeBytes, &a.ContentType, &a.SHA256, &a.Format, &a.UploadedBy, &a.UploaderName, &a.UploadedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// locate は、置き場の記録（いまの会社・添付の種類・同じ保存名のもの）から、置き場の鍵を求める。
func (m *Manager) locate(ctx context.Context, a *Attachment) (storagequota.Located, error) {
	if m.files == nil {
		return storagequota.Located{Legacy: true}, nil
	}
	return m.files.Locate(ctx, storagequota.CategoryAttachments, a.storedName)
}

// Serve は、添付ファイルを応答で渡す（Range に応える。必ず添付として渡し、ブラウザの画面の中で開かせない）。
// disposition は Content-Disposition の値。いつもアプリが中継する（署名つきの URL へは移さない）。
// 置き場の記録が無い・いまの会社のものでない・実体が無いときは、見出しを書く前に filestore.ErrNotFound を返す。
func (m *Manager) Serve(w http.ResponseWriter, r *http.Request, a *Attachment, disposition string) error {
	opts := filestore.ServeOptions{ContentType: a.ContentType, Disposition: disposition, Size: a.SizeBytes}
	loc, err := m.locate(r.Context(), a)
	if err != nil {
		return err
	}
	if loc.Legacy {
		path, err := m.resolve(a.storedName)
		if err != nil {
			return filestore.ErrNotFound
		}
		return filestore.ServeFile(w, r, path, opts)
	}
	return filestore.Serve(w, r, m.files.Store(), loc.Key, opts)
}

// SoftDelete は論理削除する。実体のファイルは残す
// （誤操作からの復旧と、バックアップの整合のため）。置いたファイルの記録にも消した日時を写す（使用量は変えない）。
func (m *Manager) SoftDelete(ctx context.Context, q store.Queryer, id int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE attachment SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL`,
		timeutil.NowString(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	if m.files != nil {
		return m.files.MarkDeleted(ctx, q, storagequota.Owner{Kind: storagequota.OwnerAttachment, ID: id})
	}
	return nil
}

// resolve は保存名から実際のパスを求める（記録の無い、前の版の置き方のファイル）。
//
// DB に入っている値であっても、保存先の外を指していないことを必ず確認する
// （万一 DB が汚染された場合の被害を抑える）。
func (m *Manager) resolve(storedName string) (string, error) {
	if storedName == "" || strings.Contains(storedName, "..") {
		return "", fmt.Errorf("添付ファイルの保存先が正しくありません")
	}
	absRoot, err := filepath.Abs(m.dir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absRoot, filepath.FromSlash(storedName))

	rel, err := filepath.Rel(absRoot, target)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("添付ファイルの保存先が正しくありません")
	}
	return target, nil
}

// contentTypeFor は拡張子から MIME 型を決める。
//
// 利用者が送ってきた Content-Type は信用しない。
// また、ブラウザで実行され得る型（html / svg / xml）は
// 一律で octet-stream として扱い、画面内で開かせない。
func contentTypeFor(ext string) string {
	switch strings.ToLower(ext) {
	case ".pdf":
		return "application/pdf"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".doc":
		return "application/msword"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".zip":
		return "application/zip"
	default:
		return "application/octet-stream"
	}
}
