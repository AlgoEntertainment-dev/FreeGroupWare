// Package server は HTTP のルーティングとハンドラを担う。
//
// 設計上の要点
//   - ルート定義に「必要な権限」と「所属モジュール」を宣言する。
//     宣言の無いルートは起動時に検出して異常終了させ、権限チェックの
//     付け忘れを構造的に防ぐ
//   - 権限はサーバー側で必ず検証する。画面の出し分けは根拠にしない
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attach"
	"gyomu/app/internal/attendance"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/board"
	"gyomu/app/internal/cashflow"
	"gyomu/app/internal/config"
	"gyomu/app/internal/cost"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/documents"
	"gyomu/app/internal/etrans"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/folderpick"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/integrations"
	"gyomu/app/internal/leave"
	"gyomu/app/internal/links"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/outbound"
	"gyomu/app/internal/purchase"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesreport"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/search"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/trash"
	"gyomu/app/internal/winenv"
)

// Server はアプリの HTTP サーバー。
type Server struct {
	db       *store.DB
	cfg      config.Config
	authn    *auth.Authenticator
	approval *approval.Engine
	backup   *backup.Manager
	attach   *attach.Manager
	// fileScan は受け取るファイルの共通の口（隔離 → 形式 → ウイルスの検査）
	fileScan *filescan.Intake
	guard    *netguard.Guard
	// lanTLS は社内 LAN の HTTPS（親機の中だけの認証局。nil なら使わない。lan_https.go）
	lanTLS *LANTLS
	osenv  winenv.Environment
	sales  *sales.Service
	// 営業日報（顧客の活動記録を実体にして、二重入力にしない）
	salesReport *salesreport.Service
	// 購買（仕入先・発注・入荷検収・仕入・買掛・支払）。
	// **払う操作はしない**（振込も口座引落しもしない。記録だけ）
	purchase *purchase.Service
	// 資金繰り（売掛の入金予定と買掛の支払予定）。**新しい記録は作らず、既存の伝票を読むだけ**
	cashflow *cashflow.Service
	// 業務のつながり（連携）。会社ごとに使うかどうかを決める。
	// **連携しなくても各機能は単独で使える**
	bizlink *bizlink.Service
	// 勤怠。修正申請の承認結果を受け取る口もここで登録される
	attendance *attendance.Service
	// 休暇。休暇の申請の承認結果を受け取る口もここで登録される
	leave *leave.Service
	// 予定・会議室
	schedule *schedule.Service
	// 社内掲示板。投稿の承認結果を受け取る口もここで登録される
	board *board.Service
	// 案件・工程・在庫・原価・経費・備品・車両・クレーム・期限通知
	opsServices
	// 資料・リンク（共有資料とリンク集）
	documents *documents.Service
	links     *links.Service
	// 電子取引データの保存（電子帳簿保存法 7 条）。元ファイルは共有資料と同じ置き場に置く
	etrans *etrans.Service
	// 給与・会計ソフトとの連携。締めた勤怠と、売上・入金・経費から作った仕訳を渡す（CSV と公式の API）
	integrations *integrations.Service
	// 社内メール。添付は置き場 files に置く（業務データの場所の mail-attachments。受け取りは共通の口を通す）
	mail *mail.Service
	// 帳票の社外送信と社外通知。社内メールとは別の仕組みで、設定しないかぎり外へは送らない
	outbound *outbound.Service
	// files はファイルの置き場（置いたファイルの記録・使用量。業務データの場所のフォルダ）
	files *storagequota.Service
	// 業務データの保存場所（nil なら、設定ファイル・環境変数で置き場を決めている。handlers_storage.go）
	storage *StorageOptions
	version string
	// search は横断検索。ownsSearch は、このサーバーが作ったもの（Close で閉じる）
	search     *search.Service
	ownsSearch bool
	// trash は、ごみ箱（戻す・完全削除・毎日の片付け。handlers_trash.go）
	trash *trash.Engine
	// eraseScheduled は、会社のデータの全消去を予約したこと（次の起動で消す。予約のあいだは、ほかの操作を断る。handlers_erase.go）
	eraseScheduled atomic.Bool
	// maint は、アプリを止めるところかと、受け付け済みの作業の数（maintenance.go）
	maint maintenanceState
	// metrics は、この 5 分の要求と誤り（health.go）
	metrics requestMetrics
	// folderPicker・pickerCheck は、親機の画面に Windows のフォルダを選ぶ窓を出す口と、出せるかの確かめ（handlers_backup_destination.go）
	folderPicker folderpick.Picker
	pickerCheck  func() (bool, string)
	// destSystem は、保存先の確かめの「置けない場所」を決める環境（nil ならこの PC）
	destSystem datalocation.System
	// restoreStop は、バックアップから戻す準備をしているあいだ、登録・変更を止めている印（restore_stop.go）
	restoreStop atomic.Pointer[restoreStopState]
	// joinLimit は、招待のリンクの合言葉の違う・無い招待を試した数（送信元ごとと全体。総当たりを止める。handlers_invite.go）
	joinLimit *failureLimiter
	// refusals は、認証の無い要求・認証の通らなかった要求を断った数（業務の DB に残さずメモリーの中で数える。refusals.go）
	refusals *refusalStats

	mux *http.ServeMux
}

// Options は Server の依存。
type Options struct {
	DB       *store.DB
	Config   config.Config
	Auth     *auth.Authenticator
	Approval *approval.Engine
	Backup   *backup.Manager
	Attach   *attach.Manager
	// FileScan は受け取るファイルの共通の口（添付と同じものを渡す）。nil なら、検査を省かずに、どのファイルも受け付けない
	// （試験では、差し替えの検査器 scantest で作る）
	FileScan *filescan.Intake
	Guard    *netguard.Guard
	// LANTLS は社内 LAN の HTTPS（nil なら使わない）。起動の組み立てが、server.New のあとで中身を入れる（使ってよい名前を読んでから作るため）
	LANTLS  *LANTLS
	OSEnv   winenv.Environment
	Version string
	// Storage は業務データの保存場所（記録で持つとき）。nil なら、設定ファイル・環境変数で置き場を決めている（画面からは移さない）
	Storage *StorageOptions
	// FileStore はファイルの置き場（添付と同じものを渡す）。nil なら設定のフォルダに置く
	FileStore *storagequota.Service
	// Search は横断検索。nil なら、業務データの場所の search に索引を置いて作る
	// （最初の検索の中で索引を作り終えてから返す。試験用。本番は起動の組み立てが作って背景の係を動かす）
	Search *search.Service
	// FolderPicker は、親機の画面に Windows のフォルダを選ぶ窓を出す口（nil なら出さない。試験では差し替える）。
	// FolderPickerAvailable は、この起動で窓を出せるかの確かめ（nil なら出せるとみなす）。
	FolderPicker          folderpick.Picker
	FolderPickerAvailable func() (bool, string)
	// DestinationSystem は、バックアップの保存先の確かめで「置けない場所」（一時フォルダ・OneDrive など）を決める環境（nil ならこの PC。
	// 試験で差し替える。試験の一時フォルダを保存先に選べるように）
	DestinationSystem datalocation.System
}

// handlerFunc はエラーを返せるハンドラ。エラーは共通の整形で応答へ変換する。
type handlerFunc func(http.ResponseWriter, *http.Request) error

// route は 1 つの経路の宣言。
type route struct {
	method  string
	pattern string
	handler handlerFunc

	// public が true のときだけログイン不要。既定はログイン必須。
	public bool
	// permission は必要な権限。public でない場合は必ず指定する。
	// 「ログインしていれば誰でも」の場合は permAuthenticatedOnly を使う。
	permission string
	// module は所属モジュール。無効なモジュールの経路は遮断する。
	module string
	// allowDuringSetup が true なら初期設定が終わっていなくても使える。
	allowDuringSetup bool
	// allowDuringPasswordChange が true なら、パスワードの変更を求められている間も使える（パスワードの変更だけ）。
	allowDuringPasswordChange bool
	// allowDuringErase が true なら、会社のデータの全消去を予約したあいだも使える（全消去の状態・取りやめだけ）。
	allowDuringErase bool
	// wholeCompany が true の経路は、会社全体のデータ（全データの持ち出し・バックアップと表ごとの件数・保存場所・全消去・操作履歴・
	// 検索の索引の件数など）を扱い、役割の範囲（部署・自分）で絞れないため、その権限の範囲が「全社」の人だけが使える。
	wholeCompany bool
	// auditFailureAction が空でないとき、この経路が**断られた**ときにも操作履歴へ残す
	// （だれが・だれに・何を・いつ・成否。2026-09-19 の持ち主の判断）。
	//
	// 付けるのは**ユーザーの管理の、変える操作だけ**。見るだけの口には付けない
	// （番号を順に試されると、消せない操作履歴が埋まるため）。
	auditFailureAction string
	// auditFailureTarget は、その記録の対象の種類（いまは app_user だけ）。
	auditFailureTarget string
}

// permAuthenticatedOnly は「ログインしていれば誰でも使える」ことを明示する印。
// 権限の指定漏れと区別するため、空文字ではなくこの値を使う。
const permAuthenticatedOnly = "-"

// New は Server を組み立てる。ルート定義に不備があればエラーを返す。
func New(opts Options) (*Server, error) {
	fileScan := opts.FileScan
	if fileScan == nil {
		fileScan = filescan.New(filescan.Options{Dir: opts.Config.QuarantineDir(), DB: opts.DB})
	}
	files := opts.FileStore
	if files == nil {
		st, err := filestore.NewLocal(map[string]string{
			storagequota.CategoryAttachments:     opts.Config.AttachmentDir(),
			storagequota.CategorySharedDocuments: opts.Config.SharedDocumentDir(),
			storagequota.CategoryMailAttachments: opts.Config.MailAttachmentDir(),
		})
		if err != nil {
			return nil, err
		}
		files = storagequota.New(storagequota.Options{DB: opts.DB, Store: st})
	}
	s := &Server{
		db:       opts.DB,
		cfg:      opts.Config,
		authn:    opts.Auth,
		approval: opts.Approval,
		backup:   opts.Backup,
		attach:   opts.Attach,
		guard:    opts.Guard,
		lanTLS:   opts.LANTLS,
		osenv:    opts.OSEnv,
		version:  opts.Version,
		// 販売業務。承認の結果（見積の確定・請求書の発行など）を受け取る口もここで登録される
		sales:       sales.NewService(opts.DB, opts.Approval),
		salesReport: salesreport.NewService(opts.DB),
		purchase:    newPurchaseService(opts.DB, opts.Approval),
		bizlink:     bizlink.NewService(opts.DB),
		cashflow:    cashflow.NewService(opts.DB),
		attendance:  attendance.NewService(opts.DB, opts.Approval),
		leave:       leave.NewService(opts.DB, opts.Approval),
		schedule:    schedule.NewService(opts.DB),
		board:       board.NewService(opts.DB, opts.Approval),
		// 案件・工程・在庫・原価・経費・備品・車両・クレーム・期限通知
		opsServices: newOpsServices(opts.DB, opts.Approval),
		// 受け取るファイルの共通の口（添付・共有資料の新規と新しい版は、すべてここを通る）
		fileScan: fileScan,
		// 共有資料のファイルは、置き場（業務データの場所の shared-documents）に置く（版はすべて残す）
		documents: documents.NewService(opts.DB, documents.NewFilesWith(opts.Config.SharedDocumentDir(), opts.Config.SharedDocumentMaxBytes(), fileScan, files)),
		links:     links.NewService(opts.DB),
		// 電子取引データの元ファイルは、共有資料と同じ置き場（業務データの場所の shared-documents）に置く。
		// 置いたファイルの記録の持ち主だけを分ける
		etrans: etrans.NewService(opts.DB, etrans.NewFiles(opts.Config.SharedDocumentDir(),
			opts.Config.SharedDocumentMaxBytes(), fileScan, files)),
		// 社内メールの添付は、添付・共有資料と同じ置き場（業務データの場所の mail-attachments。記録・使用量も同じ）に置く。1 ファイルの上限と受け付ける形式は添付ファイルと同じ決まり（数と合計は社内メールの設定）
		mail: mail.NewService(opts.DB, mail.NewFiles(opts.Config.MailAttachmentDir(), files, fileScan,
			opts.Config.AttachmentMaxBytes(), opts.Config.Storage.AttachmentAllowedExt)),
		// 帳票の社外送信。送るのは、発行した時点で固定した写しから作った PDF だけ（outbound_documents.go）
		outbound: outbound.NewService(opts.DB, outboundDocs{db: opts.DB, brand: opts.Config.Brand.DisplayName}),
		files:    files,
		storage:  opts.Storage,
	}
	// 給与・会計ソフトとの連携。締めた月の勤怠は、勤怠の読み取りだけの口から読む
	s.integrations = integrations.NewService(opts.DB, s.attendance)
	// 認証の無い要求・認証の通らなかった要求を断った数（業務の DB に残さず、メモリーの中で数える。refusals.go）
	s.refusals = newRefusalStats(refusalSummaryEvery)
	// 保存してある VPN の接続元の範囲と、使ってよい名前を、接続元の確かめに入れる（handlers_network.go）
	if s.guard != nil {
		s.loadNetworkSettings(context.Background())
	}
	// 横断検索。見る権限の決まりのうち、この層が持っているもの（申請・お知らせ・期限）は、一覧と同じ関数を渡す
	s.search = opts.Search
	if s.search == nil {
		s.search = search.New(search.Options{DB: opts.DB, Dir: opts.Config.SearchIndexDir(), Approval: opts.Approval, SyncInitialBuild: true})
		s.ownsSearch = true
	}
	s.search.SetProviders(search.Providers{
		ApprovalViewer:     s.approvalViewer,
		NotificationFilter: s.notificationFilter,
		DeadlineVisible:    s.deadlineVisibleFor,
		// 予定の代理: 予定の画面と同じ Grants で、中身を任された他人の非公開の予定を足す
		ScheduleDelegation: s.searchScheduleDelegation,
	})
	// ごみ箱。完全削除で消すファイルは、添付ファイル・共有資料と同じ置き場（files）を通して消す
	// （置いたファイルの記録と使用量を同じ取引で直し、実体はローカルのフォルダから消す）。
	// フォルダは、記録の無い前の版のファイルと、ローカルの置き場のファイルを保存名で消すときだけ使う
	s.trash = trash.NewEngine(trash.Options{
		DB: opts.DB, Files: files, AttachmentDir: opts.Config.AttachmentDir(), SharedDocumentDir: opts.Config.SharedDocumentDir(),
		Hooks: trash.Hooks{
			// 作業の記録を戻すときは、登録と同じ決まり（締めた月・勤怠の労働時間）で確かめる
			WorkLogDay: cost.CheckWorkDay,
			// 予定を戻すときは、部屋・車の予約の重なりを確かめる（くり返しの回を含む）
			ScheduleConflicts: schedule.CheckRestore,
		},
	})
	s.initErase()
	// バックアップの保存先を選ぶ窓・戻す準備のあいだの登録・変更の止め
	s.folderPicker, s.pickerCheck = opts.FolderPicker, opts.FolderPickerAvailable
	s.destSystem = opts.DestinationSystem
	s.initRestoreStop()
	s.joinLimit = newFailureLimiter(joinFailuresPerClient, joinFailuresTotal, joinFailureWindow)

	routes := s.routes()
	if err := validateRoutes(routes); err != nil {
		return nil, err
	}

	s.mux = http.NewServeMux()
	for _, rt := range routes {
		s.mux.Handle(rt.method+" "+rt.pattern, s.wrap(rt))
	}
	// 画面（React のビルド成果物）
	s.mux.Handle("GET /", s.staticHandler())

	return s, nil
}

// validateRoutes は権限の指定漏れと綴り違いを検出する。
func validateRoutes(routes []route) error {
	var problems []string
	seen := map[string]bool{}

	for _, rt := range routes {
		key := rt.method + " " + rt.pattern
		if seen[key] {
			problems = append(problems, fmt.Sprintf("経路が重複しています: %s", key))
		}
		seen[key] = true

		if rt.public {
			if rt.permission != "" {
				problems = append(problems,
					fmt.Sprintf("%s: public な経路に権限が指定されています", key))
			}
			continue
		}
		switch {
		case rt.permission == "":
			problems = append(problems,
				fmt.Sprintf("%s: 必要な権限が宣言されていません", key))
		case rt.permission == permAuthenticatedOnly:
			// ログインのみで可
		case !rbac.IsKnownPermission(rt.permission):
			problems = append(problems,
				fmt.Sprintf("%s: 未定義の権限です: %s", key, rt.permission))
		}
		if rt.module != "" {
			if _, ok := modules.Get(rt.module); !ok {
				problems = append(problems,
					fmt.Sprintf("%s: 未定義のモジュールです: %s", key, rt.module))
			}
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("ルート定義に問題があります:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// Handler はミドルウェアを適用した最終的なハンドラを返す。
func (s *Server) Handler() http.Handler {
	// 接続元・名前の確かめ（netguard）は、防御の見出しの内側・アクセスログの外側に置く。断った接続は、
	// netguard が接続元つき・回数を絞って記録する（大量の接続でアクセスログがあふれないように）。案内の画面にも防御の見出しが付く。
	// この 5 分の要求と誤りの数（死活の確かめに出す）は、いちばん外で数える
	return httpx.Chain(s.mux,
		s.metrics.middleware,
		httpx.Recover,
		httpx.RequestID,
		// 本文のある要求は、本文を読み終えるまでの期限を付ける（bodydeadline.go）
		bodyReadDeadline,
		httpx.SecurityHeaders,
		s.guard.Middleware,
		// 社内 LAN の HTTPS を使うとき: TLS は Secure の Cookie・社内 LAN からの平文は https の案内だけ（lan_https.go）
		s.lanTLSGate,
		httpx.AccessLog,
		httpx.CSRF,
	)
}

// wrap は 1 つの経路に、認証・初期設定・モジュール・権限の検査を被せる。
func (s *Server) wrap(rt route) http.Handler {
	// 時間のかかる取り出し（書き出し・ファイルの取り出し）か。書き込みを止めているあいだは新しく受け付けない（maintenance.go）
	long := longRoute(rt)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 押し直し（同じ送信の識別子）に前の結果を返したら、応答に X-Gyomu-Replay を付ける（idempotency.go）
		w, r = withReplayMark(w, r)
		ctx := r.Context()

		// 0) 会社のデータの全消去を予約したあいだは、ログイン・全消去の状態・取りやめのほかは断る（handlers_erase.go）
		if s.eraseScheduled.Load() && !rt.public && !rt.allowDuringErase {
			httpx.WriteError(w, r, eraseScheduledError())
			return
		}
		// 0') バックアップから戻す準備をしているあいだは、登録・変更を断る（見る・ログイン・準備の取り消しは通す。restore_stop.go）
		if err := s.restoreStopBlocks(r, rt); err != nil {
			httpx.WriteError(w, r, err)
			return
		}

		// 1) 初期設定が済んでいるか
		if !rt.allowDuringSetup {
			done, err := s.setupCompleted(ctx)
			if err != nil {
				httpx.WriteError(w, r, httpx.Internal(err))
				return
			}
			if !done {
				httpx.WriteError(w, r, &httpx.APIError{
					Status:  http.StatusServiceUnavailable,
					Code:    "setup_required",
					Message: "初期設定が完了していません。",
					Remedy:  "最初に会社情報と管理者の登録を行ってください。",
				})
				return
			}
		}

		// 2) 認証
		if !rt.public {
			principal, sess, token, err := s.authenticateSession(r)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			// パスワードの変更を求められている間（管理者が再設定した・最初のログイン）は、パスワードの変更だけを受け付ける。
			// ログアウトと起動時の状態（/api/bootstrap）はログインを問わない経路のため、ここを通らない
			if sess.MustChangePassword && !rt.allowDuringPasswordChange {
				httpx.WriteError(w, r, passwordChangeRequired())
				return
			}
			ctx = withPrincipal(ctx, principal)
			ctx = withSessionToken(ctx, token)
			r = r.WithContext(ctx)
			// 権限・会社で使う機能の「印」を返す。画面はこれが変わったら読み直す
			// （管理者が権限を変えたとき、ログイン中の人のメニュー・画面にも次の操作から反映する）
			if stamp, err := s.accessStamp(ctx, principal); err == nil {
				w.Header().Set(accessStampHeader, stamp)
			}
			// 画面が思っている利用者と、いまのログインの利用者が違えば、状態を変える操作を断る
			// （別のタブで別の人がログインし直したあとに、前の人の入力のまま保存・承認しないように。idempotency.go）
			if err := checkExpectedUser(r, principal); err != nil {
				httpx.WriteError(w, r, err)
				return
			}

			// 3) モジュールが有効か
			if rt.module != "" {
				enabled, err := modules.IsEnabled(ctx, s.db.Read(), rt.module)
				if err != nil {
					httpx.WriteError(w, r, httpx.Internal(err))
					return
				}
				if !enabled {
					httpx.WriteError(w, r, &httpx.APIError{
						Status:  http.StatusNotFound,
						Code:    "module_disabled",
						Message: fmt.Sprintf("「%s」は現在使用できません。", modules.Name(rt.module)),
						Remedy:  "管理者に「使う機能の選択」から有効にしてもらってください。",
					})
					return
				}
			}

			// 4) 権限
			if rt.permission != permAuthenticatedOnly {
				scope, err := principal.Require(rt.permission)
				if err != nil {
					httpx.WriteError(w, r, httpx.Forbidden(""))
					return
				}
				// 会社全体のデータを扱う経路は、範囲で絞れないため、その権限の範囲が「全社」の人だけ（範囲の外の件数を知らせない）
				if rt.wholeCompany && scope != rbac.ScopeAll {
					httpx.WriteError(w, r, httpx.Forbidden("会社全体のデータを扱う画面のため、この権限の見える範囲が「全社」の方だけが使えます。"))
					return
				}
			}
		}

		// 5) 書き込みを止めているあいだ・アプリを止めるところでは、新しい登録・変更と長い作業（書き出し・ファイルの取り出し）を
		//    受け付けない（maintenance.go）
		if e := s.maintenanceGate(w, r, long); e != nil {
			httpx.WriteError(w, r, e)
			return
		}
		// 受け付けた登録・変更と長い作業を数える（止めるときに、終わるのを待つ）
		defer s.maint.begin(r.Method, long)()

		if err := rt.handler(w, r); err != nil {
			e := translateError(err)
			s.recordRefusal(r, e, rt)
			httpx.WriteError(w, r, e)
		}
	})
}

// authenticateSession は、ログイン中の利用者と、そのセッションの状態（パスワードの変更を求められているかなど）を解決する。
func (s *Server) authenticateSession(r *http.Request) (*rbac.Principal, *auth.SessionInfo, string, error) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, nil, "", httpx.Unauthorized()
	}

	info, err := s.authn.Sessions().Lookup(r.Context(), cookie.Value)
	if err != nil {
		if errors.Is(err, auth.ErrUserInactive) {
			return nil, nil, "", userInactiveError()
		}
		return nil, nil, "", httpx.Unauthorized()
	}

	principal, err := rbac.LoadPrincipal(r.Context(), s.db.Read(), info.UserID)
	if err != nil {
		// 消された利用者（deleted_at）。ふつうは消すときに is_active も 0 にするので上で弾けるが、
		// 記録が食い違っていても、内部の誤り（500）ではなく「使えません」として断る（R-25）
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, "", userInactiveError()
		}
		return nil, nil, "", httpx.Internal(err)
	}
	return principal, info, cookie.Value, nil
}

// userInactiveError は、無効にした・消した利用者への断り（どちらも同じ応答にし、どちらなのかを知らせない）。
func userInactiveError() *httpx.APIError {
	return &httpx.APIError{
		Status:  http.StatusForbidden,
		Code:    "user_inactive",
		Message: "このユーザーは現在利用できません。",
		Remedy:  "管理者にお問い合わせください。",
	}
}

// passwordChangeRequired は、パスワードの変更を求められている間に、ほかの操作をしようとしたときの応答。
func passwordChangeRequired() *httpx.APIError {
	return &httpx.APIError{
		Status:  http.StatusForbidden,
		Code:    "password_change_required",
		Message: "パスワードの変更が必要です。",
		Remedy:  "「パスワードの変更」の画面で、新しいパスワードに変えてください。変えるまで、ほかの操作はできません。",
	}
}

// translateError は内部のエラーを利用者向けの応答へ変換する。
func translateError(err error) error {
	var apiErr *httpx.APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}

	// 業務（販売・勤怠・休暇など）の入力誤り（項目ごとの説明つき）
	var verr *biz.ValidationError
	if errors.As(err, &verr) {
		e := httpx.UnprocessableEntity(verr.Message)
		for k, v := range verr.Fields {
			e.WithField(k, v)
		}
		return e
	}
	// 業務の「いまの状態ではできない操作」（過剰納品・二重請求・承認前の確定・締め済みの月の変更など）
	var serr *biz.StateError
	if errors.As(err, &serr) {
		remedy := serr.Remedy
		if remedy == "" {
			remedy = "画面を再読み込みして、最新の状態を確認してください。"
		}
		return &httpx.APIError{Status: http.StatusConflict, Code: serr.Code, Message: serr.Message, Remedy: remedy}
	}

	switch {
	case errors.Is(err, store.ErrNotFound):
		return httpx.NotFound("")
	case errors.Is(err, store.ErrConflict):
		return httpx.Conflict()
	case errors.Is(err, rbac.ErrForbidden):
		return httpx.Forbidden("")

	case errors.Is(err, approval.ErrNotAssignee):
		return httpx.Forbidden("この申請の承認者に指定されていません。")
	case errors.Is(err, approval.ErrOwnRequest):
		return httpx.Forbidden("ご自身の申請は、代理として承認・差戻し・却下できません。ほかの承認者に操作してもらってください。")
	case errors.Is(err, approval.ErrAlreadyActed):
		return &httpx.APIError{
			Status: http.StatusConflict, Code: "already_acted",
			Message: "この申請にはすでに操作済みです。",
			Remedy:  "画面を再読み込みして、最新の状態を確認してください。",
		}
	case errors.Is(err, approval.ErrInvalidState):
		return &httpx.APIError{
			Status: http.StatusConflict, Code: "invalid_state",
			Message: err.Error(),
			Remedy:  "画面を再読み込みして、最新の状態を確認してください。",
		}
	case errors.Is(err, approval.ErrNoApprover):
		return &httpx.APIError{
			Status: http.StatusUnprocessableEntity, Code: "approval_not_configured",
			Message: err.Error(),
			Remedy:  "管理者が「承認設定」の画面で、この手続きの承認する人を見直すと申請できます（上長がいない方には、決まった人や役割で承認する段にするなど）。管理者でない方は、管理者にお知らせください。",
		}
	case errors.Is(err, approval.ErrNoRoute), errors.Is(err, approval.ErrNotApprovable):
		return &httpx.APIError{
			Status: http.StatusUnprocessableEntity, Code: "approval_not_configured",
			Message: err.Error(),
			Remedy:  "管理者が「承認設定」の画面で、この手続きの承認ルート（だれが承認するか）を作ると申請できます。管理者でない方は、管理者にお知らせください。",
		}
	case errors.Is(err, approval.ErrLocked):
		return &httpx.APIError{
			Status: http.StatusConflict, Code: "approval_locked",
			Message: "申請中のため変更できません。",
			Remedy:  "申請を取り下げてから編集してください。",
		}
	}
	return httpx.Internal(err)
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

func (s *Server) setupCompleted(ctx context.Context) (bool, error) {
	var v string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT value FROM app_setting WHERE key = 'setup.completed'`).Scan(&v)
	if err != nil {
		return false, err
	}
	return v == "true", nil
}

// pathID はパス変数を int64 として取り出す。
func pathID(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, httpx.BadRequest(
			"指定された番号が正しくありません。",
			"一覧から選び直してください。")
	}
	return id, nil
}

// queryInt はクエリ文字列から整数を取り出す（無ければ既定値）。
func queryInt(r *http.Request, name string, def int) int {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

// auditEntryBase は監査ログの共通項目を組み立てる。
// recordRefusal は、断られたユーザーの管理の操作を、操作履歴へ「失敗」として残す。
//
// なぜ要るか（2026-09-19 の持ち主の判断）
//
//	「実行者、対象者、操作種別、時刻、成否を監査記録へ残す」。
//	これまで操作履歴に入るのはやり終えた操作だけで、「他人の権限を上げようとして断られた」ことが
//	どこにも残らなかった。
//
// 残す条件
//   - 経路に auditFailureAction が付いていること（ユーザーの管理の、変える操作だけ）
//   - ログイン中であること（だれがやったか分からない記録は残さない）
//   - 4xx・5xx で断られたこと
//
// 残さないもの: 入力された値（パスワード・新しい役割の中身）。残すのは、断った答えの種類と番号だけ。
func (s *Server) recordRefusal(r *http.Request, err error, rt route) {
	if rt.auditFailureAction == "" || err == nil {
		return
	}
	status, code := http.StatusInternalServerError, ""
	var apiErr *httpx.APIError
	if errors.As(err, &apiErr) {
		status, code = apiErr.Status, apiErr.Code
	}
	p := principalFrom(r.Context())
	if p == nil {
		return
	}
	entry := auditEntryBase(r)
	entry.Action = rt.auditFailureAction
	entry.TargetType = rt.auditFailureTarget
	entry.Outcome = audit.OutcomeFailure
	if id, err := pathID(r, "id"); err == nil {
		entry.TargetID = &id
	}
	entry.Summary = fmt.Sprintf("%s を断りました（%d）", audit.ActionLabel(rt.auditFailureAction), status)
	// 断った理由は、答えの種類と番号だけ（入力された値は入れない）
	entry.Detail = map[string]any{"status": status, "code": code}
	audit.Record(r.Context(), s.db.Write(), entry)
}

// SalesService は販売の業務（決まった時刻の処理から使う。定期請求の見回り）。
func (s *Server) SalesService() *sales.Service { return s.sales }

func auditEntryBase(r *http.Request) audit.Entry {
	p := principalFrom(r.Context())
	e := audit.Entry{
		IP:        netguard.RemoteIP(r),
		UserAgent: r.UserAgent(),
		RequestID: httpx.RequestIDFrom(r.Context()),
	}
	if p != nil {
		id := p.UserID
		e.ActorUserID = &id
		e.ActorLoginID = p.LoginID
	}
	return e
}
