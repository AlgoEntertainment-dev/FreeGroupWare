package server

import (
	"gyomu/app/internal/audit"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
)

// routes は全経路の宣言。
//
// 各行に「必要な権限」を必ず書く。書き忘れた経路は
// validateRoutes が起動時に検出し、サーバーを起動させない。
func (s *Server) routes() []route {
	return append([]route{
		// --- 認証不要 ----------------------------------------------------
		{method: "GET", pattern: "/api/branding", handler: s.handleBranding, public: true, allowDuringSetup: true},
		{method: "GET", pattern: "/api/bootstrap", handler: s.handleBootstrap, public: true, allowDuringSetup: true},
		// 機械が読む死活の確かめ（会社・利用者・場所・秘密は返さない。health.go）
		{method: "GET", pattern: "/api/health", handler: s.handleHealth, public: true, allowDuringSetup: true},
		// スマートフォンの「ホーム画面に追加」の名前と絵（設定の製品名・基調色から組み立てる。
		// 業務データは入らない。handlers_pwa.go）
		{method: "GET", pattern: "/manifest.webmanifest", handler: s.handleWebManifest, public: true, allowDuringSetup: true},
		{method: "GET", pattern: "/icons/{name}", handler: s.handleAppIcon, public: true, allowDuringSetup: true},
		{method: "GET", pattern: "/apple-touch-icon.png", handler: s.handleAppleTouchIcon, public: true, allowDuringSetup: true},
		{method: "POST", pattern: "/api/setup", handler: s.handleSetup, public: true, allowDuringSetup: true},
		{method: "POST", pattern: "/api/auth/login", handler: s.handleLogin, public: true},
		// 招待のリンクを開いた人の参加（ログインの前。合言葉のハッシュで招待を引き、この会社の利用者だけを作る。
		// 会社は作らない。合言葉の違う要求は送信元ごとと全体で数えて断る。handlers_invite.go）
		{method: "POST", pattern: "/api/join/preview", handler: s.handleJoinPreview, public: true},
		{method: "POST", pattern: "/api/join", handler: s.handleJoin, public: true},
		{method: "POST", pattern: "/api/auth/logout", handler: s.handleLogout, public: true},
		// 再認証（完全削除・会社のデータの全消去など、取り消せない操作の直前）
		{method: "POST", pattern: "/api/auth/reauth", handler: s.handleReauth, permission: permAuthenticatedOnly, allowDuringErase: true},
		{method: "GET", pattern: "/api/auth/reauth", handler: s.handleReauthStatus, permission: permAuthenticatedOnly, allowDuringErase: true},

		// --- 横断検索。ログインしていればだれでも。種類ごとの見る権限は検索の中で確かめる。
		//     検索語は本文で送る（URL・アクセスの記録に残さない）。索引の状況と作り直しは search.index:manage ---
		{method: "POST", pattern: "/api/search", handler: s.handleSearch, permission: permAuthenticatedOnly},
		{method: "GET", pattern: "/api/search/meta", handler: s.handleSearchMeta, permission: permAuthenticatedOnly},
		// 索引の状況は、種類ごとの件数（会社全体）を出すため、その権限の範囲が「全社」の人だけ（wholeCompany）
		{method: "GET", pattern: "/api/admin/search/status", handler: s.handleSearchStatus, permission: rbac.PermSearchIndexManage, wholeCompany: true},
		{method: "POST", pattern: "/api/admin/search/reindex", handler: s.handleSearchReindex, permission: rbac.PermSearchIndexManage, wholeCompany: true},

		// --- 本人 --------------------------------------------------------
		{method: "GET", pattern: "/api/me", handler: s.handleMe, permission: permAuthenticatedOnly},
		{method: "POST", pattern: "/api/me/password", handler: s.handleChangeOwnPassword, permission: permAuthenticatedOnly, allowDuringPasswordChange: true},
		// ログイン中の端末（本人。1 台ずつ・いま見ている端末以外をまとめて解除。handlers_sessions.go）
		{method: "GET", pattern: "/api/me/sessions", handler: s.handleListMySessions, permission: permAuthenticatedOnly},
		{method: "DELETE", pattern: "/api/me/sessions/{id}", handler: s.handleRevokeMySession, permission: permAuthenticatedOnly},
		{method: "POST", pattern: "/api/me/sessions/revoke-others", handler: s.handleRevokeMyOtherSessions, permission: permAuthenticatedOnly},
		// 上のメニューの大分類の並び（本人が長押しで並べ替えた順。本人の分だけ）
		{method: "PUT", pattern: "/api/me/nav-order", handler: s.handleSaveNavOrder, permission: permAuthenticatedOnly},

		// --- ホーム ------------------------------------------------------
		{method: "GET", pattern: "/api/dashboard", handler: s.handleDashboard, permission: rbac.PermDashboardRead},
		// ホームに置く「よく使う画面」（本人の分だけ。置ける画面は権限・使っている機能で決まる）
		{method: "GET", pattern: "/api/me/shortcuts", handler: s.handleGetShortcuts, permission: rbac.PermDashboardRead},
		{method: "PUT", pattern: "/api/me/shortcuts", handler: s.handleSaveShortcuts, permission: rbac.PermDashboardRead},

		// --- 会社情報 ----------------------------------------------------
		{method: "GET", pattern: "/api/company", handler: s.handleGetCompany, permission: rbac.PermCompanyRead},
		{method: "PATCH", pattern: "/api/company", handler: s.handleUpdateCompany, permission: rbac.PermCompanyUpdate},

		// --- 部署 --------------------------------------------------------
		{method: "GET", pattern: "/api/departments", handler: s.handleListDepartments, permission: rbac.PermDepartmentRead},
		{method: "POST", pattern: "/api/departments", handler: s.handleCreateDepartment, permission: rbac.PermDepartmentCreate},
		{method: "PATCH", pattern: "/api/departments/{id}", handler: s.handleUpdateDepartment, permission: rbac.PermDepartmentUpdate},
		{method: "DELETE", pattern: "/api/departments/{id}", handler: s.handleDeleteDepartment, permission: rbac.PermDepartmentDelete},

		// --- 社員 --------------------------------------------------------
		{method: "GET", pattern: "/api/employees", handler: s.handleListEmployees, permission: rbac.PermEmployeeRead, module: modules.Employee},
		{method: "GET", pattern: "/api/employees/{id}", handler: s.handleGetEmployee, permission: rbac.PermEmployeeRead, module: modules.Employee},
		{method: "POST", pattern: "/api/employees", handler: s.handleCreateEmployee, permission: rbac.PermEmployeeCreate, module: modules.Employee},
		{method: "PATCH", pattern: "/api/employees/{id}", handler: s.handleUpdateEmployee, permission: rbac.PermEmployeeUpdate, module: modules.Employee},
		{method: "DELETE", pattern: "/api/employees/{id}", handler: s.handleDeleteEmployee, permission: rbac.PermEmployeeDelete, module: modules.Employee},

		// --- ユーザー ----------------------------------------------------
		{method: "GET", pattern: "/api/users", handler: s.handleListUsers, permission: rbac.PermUserRead},
		{method: "POST", pattern: "/api/users", handler: s.handleCreateUser, permission: rbac.PermUserCreate,
			auditFailureAction: audit.ActionCreate, auditFailureTarget: "app_user"},
		{method: "PATCH", pattern: "/api/users/{id}", handler: s.handleUpdateUser, permission: rbac.PermUserUpdate,
			auditFailureAction: audit.ActionUpdate, auditFailureTarget: "app_user"},
		{method: "DELETE", pattern: "/api/users/{id}", handler: s.handleDeleteUser, permission: rbac.PermUserDelete,
			auditFailureAction: audit.ActionDelete, auditFailureTarget: "app_user"},
		{method: "POST", pattern: "/api/users/{id}/password", handler: s.handleResetPassword, permission: rbac.PermUserResetPassword,
			auditFailureAction: audit.ActionPasswordReset, auditFailureTarget: "app_user"},
		{method: "POST", pattern: "/api/users/{id}/unlock", handler: s.handleUnlockUser, permission: rbac.PermUserUpdate,
			auditFailureAction: audit.ActionUpdate, auditFailureTarget: "app_user"},
		// その人のログイン中の端末（管理者。端末をなくした・辞めた人の締め出し）
		{method: "GET", pattern: "/api/users/{id}/sessions", handler: s.handleListUserSessions, permission: rbac.PermUserRead},
		{method: "DELETE", pattern: "/api/users/{id}/sessions", handler: s.handleRevokeUserSessions, permission: rbac.PermUserUpdate,
			auditFailureAction: audit.ActionUpdate, auditFailureTarget: "app_user"},
		// 人ごとの使える機能（役割とは別に、管理者が人ごとに選ぶ。見るのは役割とユーザーを見られる人、
		// 保存は役割の権限とユーザーを変えられる人だけ。ハンドラでユーザーの権限も確かめる）
		{method: "GET", pattern: "/api/access/features", handler: s.handleAccessFeatures, permission: rbac.PermRoleRead},
		{method: "GET", pattern: "/api/users/{id}/access", handler: s.handleGetUserAccess, permission: rbac.PermRoleRead},
		{method: "POST", pattern: "/api/users/{id}/access/preview", handler: s.handlePreviewUserAccess, permission: rbac.PermRoleRead},
		{method: "PUT", pattern: "/api/users/{id}/access", handler: s.handleSaveUserAccess, permission: rbac.PermRoleUpdate,
			auditFailureAction: audit.ActionAccessUpdate, auditFailureTarget: "app_user"},
		// 個別に任せた「ユーザーの管理」の範囲（古いデータの引き継ぎの確かめと、範囲の決め直し）
		{method: "GET", pattern: "/api/users/manage-scope/pending", handler: s.handlePendingManageScopes, permission: rbac.PermUserRead},
		{method: "PUT", pattern: "/api/users/{id}/manage-scope", handler: s.handleSaveManageScope, permission: rbac.PermUserUpdate,
			auditFailureAction: audit.ActionAccessUpdate, auditFailureTarget: "app_user"},
		// ログインの失敗の記録（任されている範囲の人の分。接続元ごとのまとめは全社の人だけ）
		{method: "GET", pattern: "/api/security/login-failures", handler: s.handleLoginFailures, permission: rbac.PermUserRead},
		// 社員の招待のリンク（作る・未使用の一覧・取り消す・有効期間の既定）。利用者を作れる人だけ。
		// 任された範囲・付けてよい役割の判定は、利用者の追加と同じ（handlers_invite.go）
		{method: "GET", pattern: "/api/user-invitations", handler: s.handleListInvitations, permission: rbac.PermUserCreate},
		{method: "POST", pattern: "/api/user-invitations", handler: s.handleCreateInvitation, permission: rbac.PermUserCreate,
			auditFailureAction: audit.ActionCreate, auditFailureTarget: "user_invitation"},
		{method: "DELETE", pattern: "/api/user-invitations/{id}", handler: s.handleRevokeInvitation, permission: rbac.PermUserCreate,
			auditFailureAction: audit.ActionDelete, auditFailureTarget: "user_invitation"},
		{method: "PUT", pattern: "/api/user-invitations/settings", handler: s.handleSaveInvitationSettings, permission: rbac.PermUserCreate,
			auditFailureAction: audit.ActionSettingUpdate, auditFailureTarget: "user_invitation"},

		// --- 役割と権限 --------------------------------------------------
		{method: "GET", pattern: "/api/roles", handler: s.handleListRoles, permission: rbac.PermRoleRead},
		{method: "GET", pattern: "/api/permissions", handler: s.handleListPermissions, permission: rbac.PermRoleRead},
		{method: "PUT", pattern: "/api/roles/{id}/permissions", handler: s.handleUpdateRolePermissions, permission: rbac.PermRoleUpdate},

		// --- 資料・リンク。見られない資料・リンクは 404（有るかどうかも見せない） ---
		{method: "GET", pattern: "/api/documents/meta", handler: s.handleDocumentsMeta, permission: rbac.PermDocumentRead, module: modules.Documents},
		{method: "GET", pattern: "/api/documents", handler: s.handleListDocuments, permission: rbac.PermDocumentRead, module: modules.Documents},
		{method: "POST", pattern: "/api/documents", handler: s.handleCreateDocuments, permission: rbac.PermDocumentCreate, module: modules.Documents},
		{method: "GET", pattern: "/api/documents/{id}", handler: s.handleGetDocument, permission: rbac.PermDocumentRead, module: modules.Documents},
		{method: "PATCH", pattern: "/api/documents/{id}", handler: s.handleUpdateDocument, permission: rbac.PermDocumentUpdate, module: modules.Documents},
		{method: "DELETE", pattern: "/api/documents/{id}", handler: s.handleDeleteDocument, permission: rbac.PermDocumentDelete, module: modules.Documents},
		{method: "POST", pattern: "/api/documents/{id}/versions", handler: s.handleAddDocumentVersion, permission: rbac.PermDocumentVersionCreate, module: modules.Documents},
		{method: "GET", pattern: "/api/documents/{id}/versions/{no}/download", handler: s.handleDownloadDocumentVersion, permission: rbac.PermDocumentRead, module: modules.Documents},
		{method: "GET", pattern: "/api/documents/{id}/versions/{no}/preview", handler: s.handlePreviewDocumentVersion, permission: rbac.PermDocumentRead, module: modules.Documents},
		{method: "POST", pattern: "/api/documents/{id}/versions/{no}/restore", handler: s.handleRestoreDocumentVersion, permission: rbac.PermDocumentRestore, module: modules.Documents},
		{method: "POST", pattern: "/api/document-folders", handler: s.handleCreateDocumentFolder, permission: rbac.PermDocumentFolderManage, module: modules.Documents},
		{method: "PATCH", pattern: "/api/document-folders/{id}", handler: s.handleUpdateDocumentFolder, permission: rbac.PermDocumentFolderManage, module: modules.Documents},
		{method: "DELETE", pattern: "/api/document-folders/{id}", handler: s.handleDeleteDocumentFolder, permission: rbac.PermDocumentFolderManage, module: modules.Documents},
		{method: "POST", pattern: "/api/document-categories", handler: s.handleCreateDocumentCategory, permission: rbac.PermDocumentFolderManage, module: modules.Documents},
		{method: "PATCH", pattern: "/api/document-categories/{id}", handler: s.handleUpdateDocumentCategory, permission: rbac.PermDocumentFolderManage, module: modules.Documents},
		{method: "DELETE", pattern: "/api/document-categories/{id}", handler: s.handleDeleteDocumentCategory, permission: rbac.PermDocumentFolderManage, module: modules.Documents},
		{method: "GET", pattern: "/api/links", handler: s.handleListLinks, permission: rbac.PermLinkRead, module: modules.Links},
		{method: "GET", pattern: "/api/links/meta", handler: s.handleLinksMeta, permission: rbac.PermLinkRead, module: modules.Links},
		{method: "POST", pattern: "/api/links", handler: s.handleCreateLink, permission: rbac.PermLinkManage, module: modules.Links},
		{method: "PATCH", pattern: "/api/links/{id}", handler: s.handleUpdateLink, permission: rbac.PermLinkManage, module: modules.Links},
		{method: "DELETE", pattern: "/api/links/{id}", handler: s.handleDeleteLink, permission: rbac.PermLinkManage, module: modules.Links},
		{method: "POST", pattern: "/api/link-categories", handler: s.handleCreateLinkCategory, permission: rbac.PermLinkManage, module: modules.Links},
		{method: "PATCH", pattern: "/api/link-categories/{id}", handler: s.handleUpdateLinkCategory, permission: rbac.PermLinkManage, module: modules.Links},
		{method: "DELETE", pattern: "/api/link-categories/{id}", handler: s.handleDeleteLinkCategory, permission: rbac.PermLinkManage, module: modules.Links},

		// --- 電子取引データの保存（電子帳簿保存法 7 条）。
		//     見られない記録は 404（有るかどうかも見せない）。訂正・差し替え・削除には理由が要る ---
		{method: "GET", pattern: "/api/etrans/meta", handler: s.handleEtransMeta, permission: rbac.PermEtransRead, module: modules.Etrans},
		{method: "GET", pattern: "/api/etrans", handler: s.handleListEtrans, permission: rbac.PermEtransRead, module: modules.Etrans},
		{method: "POST", pattern: "/api/etrans", handler: s.handleCreateEtrans, permission: rbac.PermEtransCreate, module: modules.Etrans},
		{method: "GET", pattern: "/api/etrans/{id}", handler: s.handleGetEtrans, permission: rbac.PermEtransRead, module: modules.Etrans},
		{method: "PATCH", pattern: "/api/etrans/{id}", handler: s.handleCorrectEtrans, permission: rbac.PermEtransCorrect, module: modules.Etrans},
		{method: "POST", pattern: "/api/etrans/{id}/file", handler: s.handleReplaceEtransFile, permission: rbac.PermEtransCorrect, module: modules.Etrans},
		{method: "GET", pattern: "/api/etrans/{id}/file", handler: s.handleEtransFile, permission: rbac.PermEtransRead, module: modules.Etrans},
		{method: "POST", pattern: "/api/etrans/{id}/links", handler: s.handleAddEtransLink, permission: rbac.PermEtransCorrect, module: modules.Etrans},
		{method: "DELETE", pattern: "/api/etrans/{id}/links/{lid}", handler: s.handleRemoveEtransLink, permission: rbac.PermEtransCorrect, module: modules.Etrans},
		{method: "DELETE", pattern: "/api/etrans/{id}", handler: s.handleDeleteEtrans, permission: rbac.PermEtransDelete, module: modules.Etrans},
		// 税務調査用の一括出力（索引の CSV・履歴・元ファイル・SHA-256 を ZIP で。見られる範囲の分だけ）
		{method: "GET", pattern: "/api/etrans/export", handler: s.handleExportEtrans, permission: rbac.PermEtransExport, module: modules.Etrans},
		// 保存期間の設定（見るのは見る権限、変えるのは設定の権限）
		{method: "GET", pattern: "/api/etrans/settings", handler: s.handleEtransSettings, permission: rbac.PermEtransRead, module: modules.Etrans},
		{method: "PUT", pattern: "/api/etrans/settings", handler: s.handleSaveEtransSettings, permission: rbac.PermEtransSetting, module: modules.Etrans},
		// 備え付ける書類（システム概要書・操作説明書・事務処理規程のひな型）
		{method: "GET", pattern: "/api/etrans-documents", handler: s.handleEtransDocuments, permission: rbac.PermEtransRead, module: modules.Etrans},
		{method: "GET", pattern: "/api/etrans-documents/{key}", handler: s.handleEtransDocument, permission: rbac.PermEtransRead, module: modules.Etrans},

		// --- 給与・会計ソフト連携。
		//     給与の書き出しは、勤怠を見られる範囲（役割の範囲）で絞る。
		//     会計は会社全体の数字を扱うため、その権限の見える範囲が「全社」の人だけ（wholeCompany） ---
		{method: "GET", pattern: "/api/integrations/payroll/meta", handler: s.handleIntegrationPayrollMeta, permission: rbac.PermIntegrationPayrollExport, module: modules.Integration},
		{method: "GET", pattern: "/api/integrations/payroll/templates", handler: s.handlePayrollTemplates, permission: rbac.PermIntegrationPayrollExport, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/payroll/templates", handler: s.handleSavePayrollTemplate, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration},
		{method: "PUT", pattern: "/api/integrations/payroll/templates/{id}", handler: s.handleSavePayrollTemplate, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration},
		{method: "DELETE", pattern: "/api/integrations/payroll/templates/{id}", handler: s.handleDeletePayrollTemplate, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration},
		// 給与ソフトから取ったサンプル CSV の 1 行目（見出し）を読んで、ひな型の下書きを作る（保存しない）
		{method: "POST", pattern: "/api/integrations/payroll/sample-headers", handler: s.handlePayrollSampleHeaders, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/payroll/preview", handler: s.handlePayrollPreview, permission: rbac.PermIntegrationPayrollExport, module: modules.Integration},
		{method: "GET", pattern: "/api/integrations/payroll/export", handler: s.handlePayrollExport, permission: rbac.PermIntegrationPayrollExport, module: modules.Integration},
		{method: "GET", pattern: "/api/integrations/payroll/exports", handler: s.handlePayrollExportHistory, permission: rbac.PermIntegrationPayrollExport, module: modules.Integration},

		{method: "GET", pattern: "/api/integrations/accounting/meta", handler: s.handleIntegrationAccountingMeta, permission: rbac.PermIntegrationJournalRead, module: modules.Integration, wholeCompany: true},
		{method: "GET", pattern: "/api/integrations/accounting/mappings", handler: s.handleAccountingMappings, permission: rbac.PermIntegrationJournalRead, module: modules.Integration, wholeCompany: true},
		{method: "POST", pattern: "/api/integrations/accounting/mappings", handler: s.handleSaveAccountingMapping, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration, wholeCompany: true},
		{method: "DELETE", pattern: "/api/integrations/accounting/mappings/{id}", handler: s.handleDeleteAccountingMapping, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration, wholeCompany: true},
		{method: "GET", pattern: "/api/integrations/accounting/names", handler: s.handleAccountingNames, permission: rbac.PermIntegrationJournalRead, module: modules.Integration, wholeCompany: true},
		{method: "PUT", pattern: "/api/integrations/accounting/names", handler: s.handleSaveAccountingNames, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration, wholeCompany: true},
		{method: "GET", pattern: "/api/integrations/accounting/templates", handler: s.handleAccountingTemplates, permission: rbac.PermIntegrationJournalRead, module: modules.Integration, wholeCompany: true},
		{method: "POST", pattern: "/api/integrations/accounting/templates", handler: s.handleSaveAccountingTemplate, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration, wholeCompany: true},
		{method: "PUT", pattern: "/api/integrations/accounting/templates/{id}", handler: s.handleSaveAccountingTemplate, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration, wholeCompany: true},
		{method: "DELETE", pattern: "/api/integrations/accounting/templates/{id}", handler: s.handleDeleteAccountingTemplate, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration, wholeCompany: true},
		{method: "POST", pattern: "/api/integrations/accounting/sample-headers", handler: s.handleAccountingSampleHeaders, permission: rbac.PermIntegrationTemplateManage, module: modules.Integration, wholeCompany: true},
		// 仕訳の候補: 作る → 見る → 承認 → 書き出し。対応表に無い区分の候補は承認も書き出しもできない
		{method: "POST", pattern: "/api/integrations/journals/build", handler: s.handleBuildJournals, permission: rbac.PermIntegrationJournalBuild, module: modules.Integration, wholeCompany: true},
		{method: "GET", pattern: "/api/integrations/journals", handler: s.handleListJournals, permission: rbac.PermIntegrationJournalRead, module: modules.Integration, wholeCompany: true},
		{method: "POST", pattern: "/api/integrations/journals/approve", handler: s.handleApproveJournals, permission: rbac.PermIntegrationJournalApprove, module: modules.Integration, wholeCompany: true},
		{method: "POST", pattern: "/api/integrations/journals/{id}/cancel", handler: s.handleCancelJournal, permission: rbac.PermIntegrationJournalApprove, module: modules.Integration, wholeCompany: true},
		{method: "POST", pattern: "/api/integrations/accounting/preview", handler: s.handleAccountingPreview, permission: rbac.PermIntegrationJournalExport, module: modules.Integration, wholeCompany: true},
		{method: "GET", pattern: "/api/integrations/accounting/export", handler: s.handleAccountingExport, permission: rbac.PermIntegrationJournalExport, module: modules.Integration, wholeCompany: true},
		{method: "GET", pattern: "/api/integrations/accounting/exports", handler: s.handleAccountingExportHistory, permission: rbac.PermIntegrationJournalRead, module: modules.Integration, wholeCompany: true},

		// 相手のサービスとの連携（OAuth 2.0 + PKCE）。ローカル版からは外向きの HTTPS だけで、外から親機へは接続させない
		// （認可の戻りは、画面で受け取った認可コードを親機へ渡す形にしている）
		{method: "GET", pattern: "/api/integrations/connections", handler: s.handleIntegrationConnections, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/connections", handler: s.handleSaveIntegrationConnection, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "PUT", pattern: "/api/integrations/connections/{id}", handler: s.handleSaveIntegrationConnection, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/connections/{id}/authorize", handler: s.handleIntegrationAuthorize, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/connections/{id}/complete", handler: s.handleIntegrationComplete, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/connections/{id}/disconnect", handler: s.handleIntegrationDisconnect, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "GET", pattern: "/api/integrations/connections/{id}/employees", handler: s.handleIntegrationEmployeeMaps, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "PUT", pattern: "/api/integrations/connections/{id}/employees", handler: s.handleSaveIntegrationEmployeeMaps, permission: rbac.PermIntegrationConnectionManage, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/send/preview", handler: s.handleIntegrationSendPreview, permission: rbac.PermIntegrationSend, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/send", handler: s.handleIntegrationSend, permission: rbac.PermIntegrationSend, module: modules.Integration},
		{method: "GET", pattern: "/api/integrations/batches", handler: s.handleIntegrationBatches, permission: rbac.PermIntegrationSend, module: modules.Integration},
		{method: "GET", pattern: "/api/integrations/batches/{id}", handler: s.handleIntegrationBatch, permission: rbac.PermIntegrationSend, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/batches/{id}/retry", handler: s.handleIntegrationRetry, permission: rbac.PermIntegrationSend, module: modules.Integration},
		{method: "POST", pattern: "/api/integrations/batches/{id}/cancel", handler: s.handleIntegrationCancelBatch, permission: rbac.PermIntegrationSend, module: modules.Integration},

		// --- 社内メール。見られないメール・添付は 404（有るかどうかも見せない）。既読の状況は差出人だけ（ほかは 403） ---
		{method: "GET", pattern: "/api/mail/meta", handler: s.handleMailMeta, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/counts", handler: s.handleMailCounts, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/recipients", handler: s.handleMailRecipients, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/recipients/count", handler: s.handleMailRecipientCount, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/messages", handler: s.handleMailList, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/messages/bulk", handler: s.handleMailBulk, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/messages/{id}", handler: s.handleMailGet, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/messages/{id}/receipts", handler: s.handleMailReceipts, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/messages/{id}/reply", handler: s.handleMailReply, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/messages/{id}/reply-all", handler: s.handleMailReplyAll, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/messages/{id}/forward", handler: s.handleMailForward, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/drafts", handler: s.handleMailDrafts, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/drafts", handler: s.handleMailCreateDraft, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/drafts/{id}", handler: s.handleMailGetDraft, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "PUT", pattern: "/api/mail/drafts/{id}", handler: s.handleMailUpdateDraft, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "DELETE", pattern: "/api/mail/drafts/{id}", handler: s.handleMailDeleteDraft, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/drafts/{id}/send", handler: s.handleMailSend, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/drafts/{id}/attachments", handler: s.handleMailUploadAttachment, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "DELETE", pattern: "/api/mail/drafts/{id}/attachments/{aid}", handler: s.handleMailDeleteAttachment, permission: rbac.PermMailCreate, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/attachments", handler: s.handleMailAttachments, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/attachments/{id}", handler: s.handleMailDownload, permission: rbac.PermMailRead, module: modules.Mail},
		// 会社の設定（上限は管理、保持の期間は保持の権限）・統計（件数と容量だけ）
		{method: "GET", pattern: "/api/mail/settings", handler: s.handleMailSettings, permission: rbac.PermMailRead, module: modules.Mail},
		{method: "PUT", pattern: "/api/mail/settings", handler: s.handleMailSaveSettings, permission: rbac.PermMailManage, module: modules.Mail},
		{method: "PUT", pattern: "/api/mail/retention", handler: s.handleMailSaveRetention, permission: rbac.PermMailRetention, module: modules.Mail},
		{method: "GET", pattern: "/api/mail/stats", handler: s.handleMailStats, permission: rbac.PermMailStats, module: modules.Mail, wholeCompany: true},
		// 監査（理由を送るため POST。見るたびに操作履歴に残す）・会社全体からの完全削除（再認証も要る）
		{method: "POST", pattern: "/api/mail/audit/search", handler: s.handleMailAuditSearch, permission: rbac.PermMailAudit, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/audit/messages/{id}", handler: s.handleMailAuditMessage, permission: rbac.PermMailAudit, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/audit/attachments/{id}/download", handler: s.handleMailAuditAttachment, permission: rbac.PermMailAudit, module: modules.Mail},
		{method: "POST", pattern: "/api/mail/admin/purge", handler: s.handleMailPurge, permission: rbac.PermMailPurge, module: modules.Mail},

		// --- 帳票の社外送信と社外通知。社内メールとは別（社内メールは社内専用のまま、外部メールと混ざらない）。
		//     送れるのは、その帳票を見られる範囲の人だけ（ハンドラで確かめる。範囲の外は 404）。
		//     設定・送らない宛先・社外通知は会社全体の設定のため、その権限の見える範囲が「全社」の人だけ
		{method: "GET", pattern: "/api/outbound/meta", handler: s.handleOutboundMeta, permission: rbac.PermOutboundSend},
		{method: "GET", pattern: "/api/outbound/documents", handler: s.handleOutboundDocuments, permission: rbac.PermOutboundSend},
		{method: "POST", pattern: "/api/outbound/preview", handler: s.handleOutboundPreview, permission: rbac.PermOutboundSend},
		{method: "POST", pattern: "/api/outbound/send", handler: s.handleOutboundSend, permission: rbac.PermOutboundSend},
		{method: "POST", pattern: "/api/outbound/messages/{id}/resend", handler: s.handleOutboundResend, permission: rbac.PermOutboundSend},
		{method: "GET", pattern: "/api/outbound/messages", handler: s.handleOutboundHistory, permission: rbac.PermOutboundHistory},
		{method: "GET", pattern: "/api/outbound/address-changes", handler: s.handleOutboundAddressChanges, permission: rbac.PermOutboundHistory},
		{method: "GET", pattern: "/api/outbound/settings", handler: s.handleOutboundSettings, permission: rbac.PermOutboundManage, wholeCompany: true},
		{method: "PUT", pattern: "/api/outbound/settings", handler: s.handleSaveOutboundSettings, permission: rbac.PermOutboundManage, wholeCompany: true},
		// 設定の確かめは、自社の差出人あてに 1 通送ってみるだけ（取引先へは送らない）
		{method: "POST", pattern: "/api/outbound/settings/check", handler: s.handleOutboundCheck, permission: rbac.PermOutboundManage, wholeCompany: true},
		{method: "GET", pattern: "/api/outbound/suppressions", handler: s.handleOutboundSuppressions, permission: rbac.PermOutboundManage, wholeCompany: true},
		{method: "POST", pattern: "/api/outbound/suppressions", handler: s.handleOutboundSuppress, permission: rbac.PermOutboundManage, wholeCompany: true},
		{method: "DELETE", pattern: "/api/outbound/suppressions/{id}", handler: s.handleOutboundSuppressRelease, permission: rbac.PermOutboundManage, wholeCompany: true},
		// 社外通知（既定で無効。有効にする・宛先を確かめる・試験送信・止めるは、この権限の人だけ）
		{method: "GET", pattern: "/api/outbound/notices", handler: s.handleOutboundNotices, permission: rbac.PermOutboundNotice, wholeCompany: true},
		{method: "PUT", pattern: "/api/outbound/notices", handler: s.handleSaveOutboundNotices, permission: rbac.PermOutboundNotice, wholeCompany: true},
		{method: "POST", pattern: "/api/outbound/notices/stop", handler: s.handleStopOutboundNotices, permission: rbac.PermOutboundNotice, wholeCompany: true},
		{method: "POST", pattern: "/api/outbound/notices/recipients", handler: s.handleAddOutboundNoticeRecipient, permission: rbac.PermOutboundNotice, wholeCompany: true},
		{method: "POST", pattern: "/api/outbound/notices/recipients/{id}/confirm", handler: s.handleConfirmOutboundNoticeRecipient, permission: rbac.PermOutboundNotice, wholeCompany: true},
		{method: "POST", pattern: "/api/outbound/notices/recipients/{id}/stop", handler: s.handleStopOutboundNoticeRecipient, permission: rbac.PermOutboundNotice, wholeCompany: true},
		{method: "POST", pattern: "/api/outbound/notices/recipients/{id}/test", handler: s.handleTestOutboundNotice, permission: rbac.PermOutboundNotice, wholeCompany: true},

		// --- モジュール --------------------------------------------------
		{method: "GET", pattern: "/api/modules", handler: s.handleListModules, permission: rbac.PermModuleRead},
		{method: "POST", pattern: "/api/modules/{id}/enable", handler: s.handleEnableModule, permission: rbac.PermModuleUpdate},
		{method: "POST", pattern: "/api/modules/{id}/disable", handler: s.handleDisableModule, permission: rbac.PermModuleUpdate},

		// --- 操作履歴（会社全体の操作の記録。範囲で絞れないため、見える範囲が「全社」の人だけ） -------------
		{method: "GET", pattern: "/api/audit-logs", handler: s.handleListAuditLogs, permission: rbac.PermAuditRead, wholeCompany: true},

		// --- ごみ箱 -----------------------------------------
		// 一覧は、ごみ箱を見る権限と、行ごとにその種類を見る権限。削除の確かめ・まとめての削除は、種類ごとの権限をハンドラで確かめる。
		// 戻すのは、ごみ箱から戻す権限（と見る権限）か、自分で削除したものをその種類の削除の権限で（ハンドラで確かめる）
		{method: "GET", pattern: "/api/trash", handler: s.handleListTrash, permission: rbac.PermTrashRead},
		{method: "GET", pattern: "/api/trash/check", handler: s.handleTrashCheck, permission: permAuthenticatedOnly},
		{method: "POST", pattern: "/api/trash/bulk-check", handler: s.handleTrashBulkCheck, permission: permAuthenticatedOnly},
		{method: "POST", pattern: "/api/trash/bulk", handler: s.handleTrashBulk, permission: permAuthenticatedOnly},
		{method: "POST", pattern: "/api/trash/{id}/restore", handler: s.handleRestoreTrash, permission: permAuthenticatedOnly},
		// 完全削除（強い操作。直前の再認証と会社名の入力が要る）
		{method: "POST", pattern: "/api/trash/purge-preview", handler: s.handlePurgePreview, permission: rbac.PermTrashPurge},
		{method: "POST", pattern: "/api/trash/purge", handler: s.handlePurge, permission: rbac.PermTrashPurge},
		{method: "GET", pattern: "/api/trash/purge/{job}", handler: s.handlePurgeJob, permission: rbac.PermTrashPurge},
		{method: "GET", pattern: "/api/trash/settings", handler: s.handleTrashSettings, permission: rbac.PermTrashRead},
		{method: "PUT", pattern: "/api/trash/settings", handler: s.handleUpdateTrashSettings, permission: rbac.PermTrashSetting},

		// --- 会社のデータの全消去 --------------------------
		{method: "GET", pattern: "/api/erase/plan", handler: s.handleErasePlan, permission: rbac.PermCompanyErase, wholeCompany: true},
		{method: "POST", pattern: "/api/erase/start", handler: s.handleEraseStart, permission: rbac.PermCompanyErase, wholeCompany: true},
		{method: "GET", pattern: "/api/erase", handler: s.handleEraseStatus, permission: rbac.PermCompanyErase, allowDuringErase: true, wholeCompany: true},
		{method: "DELETE", pattern: "/api/erase", handler: s.handleEraseCancel, permission: rbac.PermCompanyErase, allowDuringErase: true, wholeCompany: true},

		// --- 通知 --------------------------------------------------------
		{method: "GET", pattern: "/api/notifications", handler: s.handleListNotifications, permission: rbac.PermNotificationRead},
		{method: "POST", pattern: "/api/notifications/{id}/read", handler: s.handleMarkNotificationRead, permission: rbac.PermNotificationRead},
		{method: "POST", pattern: "/api/notifications/read-all", handler: s.handleMarkAllNotificationsRead, permission: rbac.PermNotificationRead},
		// お知らせの宛先（お知らせの種類ごとに、いつも届く人のほかにだれへ届けるか）
		{method: "GET", pattern: "/api/notification-rules", handler: s.handleNotificationRules, permission: rbac.PermNotificationRuleManage},
		{method: "PUT", pattern: "/api/notification-rules/{category}", handler: s.handleSaveNotificationRule, permission: rbac.PermNotificationRuleManage},
		{method: "POST", pattern: "/api/notification-rules/{category}/preview", handler: s.handlePreviewNotificationRule, permission: rbac.PermNotificationRuleManage},

		// --- 承認 --------------------------------------------------------
		{method: "GET", pattern: "/api/approvals", handler: s.handleListApprovals, permission: rbac.PermApprovalRead},
		{method: "GET", pattern: "/api/approvals/{id}", handler: s.handleGetApproval, permission: rbac.PermApprovalRead},
		{method: "POST", pattern: "/api/approvals", handler: s.handleSubmitApproval, permission: rbac.PermApprovalSubmit},
		{method: "POST", pattern: "/api/approvals/{id}/act", handler: s.handleActOnApproval, permission: permAuthenticatedOnly},
		{method: "GET", pattern: "/api/approval-targets", handler: s.handleListApprovalTargets, permission: rbac.PermApprovalRouteRead},
		// 手続きごとの「承認が要るか・使える承認ルートがあるか」（申請の画面の近くで、承認する人が未設定だと知らせる。だれでも読める）
		{method: "GET", pattern: "/api/approval-readiness", handler: s.handleApprovalReadiness, permission: rbac.PermApprovalRead},
		{method: "PATCH", pattern: "/api/approval-targets/{code}", handler: s.handleUpdateApprovalTarget, permission: rbac.PermApprovalRouteWrite},
		{method: "GET", pattern: "/api/approval-routes", handler: s.handleListApprovalRoutes, permission: rbac.PermApprovalRouteRead},
		{method: "POST", pattern: "/api/approval-routes", handler: s.handleCreateApprovalRoute, permission: rbac.PermApprovalRouteWrite},
		{method: "PUT", pattern: "/api/approval-routes/{id}", handler: s.handleUpdateApprovalRoute, permission: rbac.PermApprovalRouteWrite},
		{method: "DELETE", pattern: "/api/approval-routes/{id}", handler: s.handleDeleteApprovalRoute, permission: rbac.PermApprovalRouteWrite},
		// 承認者を選ぶための候補一覧（承認ルートの設定画面で使う）
		{method: "GET", pattern: "/api/approval-approvers", handler: s.handleListApprovers, permission: rbac.PermApprovalRouteRead},
		// 代理承認の設定（自分の代理は承認者が、ほかの人の代理は範囲の広い人が設定する。範囲はハンドラで確かめる）
		{method: "GET", pattern: "/api/approval-delegations", handler: s.handleListDelegations, permission: rbac.PermDelegationRead},
		{method: "GET", pattern: "/api/approval-delegations/candidates", handler: s.handleDelegationCandidates, permission: rbac.PermDelegationWrite},
		{method: "POST", pattern: "/api/approval-delegations", handler: s.handleCreateDelegation, permission: rbac.PermDelegationWrite},
		{method: "PUT", pattern: "/api/approval-delegations/{id}", handler: s.handleUpdateDelegation, permission: rbac.PermDelegationWrite},
		{method: "POST", pattern: "/api/approval-delegations/{id}/end", handler: s.handleEndDelegation, permission: rbac.PermDelegationWrite},

		// --- 接続設定 ----------------------------------------------------
		{method: "GET", pattern: "/api/network", handler: s.handleGetNetwork, permission: rbac.PermNetworkRead},
		{method: "PATCH", pattern: "/api/network", handler: s.handleUpdateNetwork, permission: rbac.PermNetworkUpdate},
		{method: "POST", pattern: "/api/network/firewall", handler: s.handleConfigureFirewall, permission: rbac.PermNetworkUpdate},
		// VPN の接続元の範囲・使ってよい名前（すぐに効く）
		{method: "PUT", pattern: "/api/network/vpn-sources", handler: s.handleUpdateVPNSources, permission: rbac.PermNetworkUpdate},
		{method: "PUT", pattern: "/api/network/allowed-hosts", handler: s.handleUpdateAllowedHosts, permission: rbac.PermNetworkUpdate},
		// 社内 LAN の HTTPS（親機の中だけの認証局。公開の証明書の取り出し・作り直しは管理者だけ）
		{method: "GET", pattern: "/api/network/https", handler: s.handleGetLANHTTPS, permission: rbac.PermNetworkRead},
		{method: "PUT", pattern: "/api/network/https", handler: s.handleUpdateLANHTTPS, permission: rbac.PermNetworkUpdate},
		{method: "GET", pattern: "/api/network/https/ca-certificate", handler: s.handleDownloadLANCA, permission: rbac.PermNetworkUpdate},
		{method: "POST", pattern: "/api/network/https/regenerate-ca", handler: s.handleRegenerateLANCA, permission: rbac.PermNetworkUpdate},
		{method: "GET", pattern: "/api/system/autostart", handler: s.handleGetAutostart, permission: rbac.PermSettingRead},
		{method: "PATCH", pattern: "/api/system/autostart", handler: s.handleUpdateAutostart, permission: rbac.PermSettingUpdate},

		// --- バックアップ（会社全体のデータと表ごとの件数を扱うため、見える範囲が「全社」の人だけ） ----
		{method: "GET", pattern: "/api/backups", handler: s.handleListBackups, permission: rbac.PermBackupRead, wholeCompany: true},
		{method: "POST", pattern: "/api/backups", handler: s.handleCreateBackup, permission: rbac.PermBackupCreate, wholeCompany: true},
		{method: "POST", pattern: "/api/backups/{name}/verify", handler: s.handleVerifyBackup, permission: rbac.PermBackupRead, wholeCompany: true},
		{method: "POST", pattern: "/api/backups/{name}/restore", handler: s.handleRestoreBackup, permission: rbac.PermBackupRestore, wholeCompany: true},
		// 試しの復元・別の媒体へ写す・復元の準備の取り消し
		{method: "POST", pattern: "/api/backups/{name}/test-restore", handler: s.handleTestRestoreBackup, permission: rbac.PermBackupCreate, wholeCompany: true},
		{method: "POST", pattern: "/api/backups/{name}/copy", handler: s.handleCopyBackup, permission: rbac.PermBackupCreate, wholeCompany: true},
		{method: "DELETE", pattern: "/api/backups/restore-pending", handler: s.handleCancelRestore, permission: rbac.PermBackupRestore, wholeCompany: true},
		// 世代を残す決まりを変える前の、要る容量の見積もり・世代の置き場の大きさ（会社全体の大きさを出すため、ほかのバックアップの口と同じく「全社」の人だけ）
		{method: "POST", pattern: "/api/backups/retention/preview", handler: s.handlePreviewBackupRetention, permission: rbac.PermBackupRead, wholeCompany: true},
		{method: "GET", pattern: "/api/backups/store-stats", handler: s.handleBackupStoreStats, permission: rbac.PermBackupRead, wholeCompany: true},
		// バックアップの保存先の状態・選ぶ（親機の画面に Windows のフォルダを選ぶ窓を出す）・確かめる・変える。
		// 選ぶ・確かめる・変えるは、ハンドラで「親機の画面から・管理者・直前の再認証」を確かめる
		// （子機・社内 LAN・VPN・ふつうの API の呼び出しからは断る）
		{method: "GET", pattern: "/api/backups/destination", handler: s.handleBackupDestination, permission: rbac.PermBackupRead, wholeCompany: true},
		{method: "POST", pattern: "/api/backups/destination/pick", handler: s.handlePickBackupDestination, permission: rbac.PermSettingUpdate, wholeCompany: true},
		{method: "POST", pattern: "/api/backups/destination/check", handler: s.handleCheckBackupDestination, permission: rbac.PermSettingUpdate, wholeCompany: true},
		{method: "PUT", pattern: "/api/backups/destination", handler: s.handleChangeBackupDestination, permission: rbac.PermSettingUpdate, wholeCompany: true},
		// 同じ PC での復元の案内。戻す準備は、直前の再認証が要る（ハンドラで確かめる）
		{method: "GET", pattern: "/api/restore-wizard", handler: s.handleRestoreWizard, permission: rbac.PermBackupRestore, wholeCompany: true},
		{method: "POST", pattern: "/api/restore-wizard/inspect", handler: s.handleRestoreWizardInspect, permission: rbac.PermBackupRestore, wholeCompany: true},
		{method: "POST", pattern: "/api/restore-wizard/prepare", handler: s.handleRestoreWizardPrepare, permission: rbac.PermBackupRestore, wholeCompany: true},
		{method: "POST", pattern: "/api/restore-wizard/cancel", handler: s.handleRestoreWizardCancel, permission: rbac.PermBackupRestore, wholeCompany: true},
		// 新しい PC への復旧の結果
		{method: "GET", pattern: "/api/recovery", handler: s.handleRecoveryStatus, permission: rbac.PermBackupRead, wholeCompany: true},

		// --- 業務データの保存場所（保存・バックアップ設定。移すのは次の起動） ------------
		{method: "GET", pattern: "/api/storage", handler: s.handleStorage, permission: rbac.PermBackupRead, wholeCompany: true},
		{method: "POST", pattern: "/api/storage/check", handler: s.handleStorageCheck, permission: rbac.PermBackupRestore, wholeCompany: true},
		{method: "POST", pattern: "/api/storage/move", handler: s.handleStorageMove, permission: rbac.PermBackupRestore, wholeCompany: true},
		{method: "DELETE", pattern: "/api/storage/move", handler: s.handleStorageCancelMove, permission: rbac.PermBackupRestore, wholeCompany: true},

		// --- 添付ファイル --------------------------------------------------
		{method: "GET", pattern: "/api/attachments", handler: s.handleListAttachments, permission: rbac.PermAttachmentRead},
		{method: "POST", pattern: "/api/attachments", handler: s.handleUploadAttachment, permission: rbac.PermAttachmentCreate},
		{method: "GET", pattern: "/api/attachments/{id}/download", handler: s.handleDownloadAttachment, permission: rbac.PermAttachmentRead},
		// 削除の権限（管理者の既定）が無い人も、自分で付けたファイルを、その記録を直せるあいだは外せる（handleDeleteAttachment で確かめる）
		{method: "DELETE", pattern: "/api/attachments/{id}", handler: s.handleDeleteAttachment, permission: rbac.PermAttachmentCreate},
		// ウイルス検査の状態と、最近受け付けなかったファイル（操作履歴を見られる人だけ）
		{method: "GET", pattern: "/api/file-scan", handler: s.handleFileScanStatus, permission: rbac.PermAuditRead, wholeCompany: true},
		{method: "POST", pattern: "/api/file-scan/check", handler: s.handleFileScanCheck, permission: rbac.PermAuditRead, wholeCompany: true},
		// ファイルの使用量と、置き場の照らし合わせ（報告だけ）
		{method: "GET", pattern: "/api/file-storage", handler: s.handleFileStorage, permission: rbac.PermBackupRead, wholeCompany: true},
		{method: "POST", pattern: "/api/file-storage/reconcile", handler: s.handleFileStorageReconcile, permission: rbac.PermBackupRestore, wholeCompany: true},

		// --- 販売: 共通 ------------------------------------------------------
		// 入力途中の金額計算（保存しない。計算をサーバーだけで行うため）
		{method: "POST", pattern: "/api/sales/calc", handler: s.handleSalesCalc, permission: permAuthenticatedOnly},
		{method: "GET", pattern: "/api/sales/staff-options", handler: s.handleSalesStaffOptions, permission: rbac.PermCustomerRead, module: modules.Customer},
		// 担当部署の選択肢（どの操作・一覧かは perm で指定し、その権限をハンドラが確かめる）
		{method: "GET", pattern: "/api/sales/department-options", handler: s.handleSalesDepartmentOptions, permission: permAuthenticatedOnly},

		// --- 顧客 ------------------------------------------------------------
		{method: "GET", pattern: "/api/customers", handler: s.handleListCustomers, permission: rbac.PermCustomerRead, module: modules.Customer},
		{method: "GET", pattern: "/api/customers/export", handler: s.handleExportCustomers, permission: rbac.PermCustomerRead, module: modules.Customer},
		{method: "GET", pattern: "/api/customers/duplicates", handler: s.handleCustomerDuplicates, permission: rbac.PermCustomerRead, module: modules.Customer},
		{method: "GET", pattern: "/api/customers/{id}", handler: s.handleGetCustomer, permission: rbac.PermCustomerRead, module: modules.Customer},
		{method: "POST", pattern: "/api/customers", handler: s.handleCreateCustomer, permission: rbac.PermCustomerCreate, module: modules.Customer},
		{method: "PATCH", pattern: "/api/customers/{id}", handler: s.handleUpdateCustomer, permission: rbac.PermCustomerUpdate, module: modules.Customer},
		{method: "DELETE", pattern: "/api/customers/{id}", handler: s.handleDeleteCustomer, permission: rbac.PermCustomerDelete, module: modules.Customer},
		{method: "POST", pattern: "/api/customers/{id}/contacts", handler: s.handleSaveContact, permission: rbac.PermCustomerUpdate, module: modules.Customer},
		{method: "PATCH", pattern: "/api/customers/{id}/contacts/{cid}", handler: s.handleSaveContact, permission: rbac.PermCustomerUpdate, module: modules.Customer},
		{method: "DELETE", pattern: "/api/customers/{id}/contacts/{cid}", handler: s.handleDeleteContact, permission: rbac.PermCustomerUpdate, module: modules.Customer},
		{method: "POST", pattern: "/api/customers/{id}/activities", handler: s.handleAddActivity, permission: rbac.PermCustomerUpdate, module: modules.Customer},

		// --- 見積 ------------------------------------------------------------
		{method: "GET", pattern: "/api/quotes", handler: s.handleListQuotes, permission: rbac.PermQuoteRead, module: modules.Quote},
		{method: "GET", pattern: "/api/quotes/export", handler: s.handleExportQuotes, permission: rbac.PermQuoteRead, module: modules.Quote},
		{method: "GET", pattern: "/api/quotes/{id}", handler: s.handleGetQuote, permission: rbac.PermQuoteRead, module: modules.Quote},
		{method: "GET", pattern: "/api/quotes/{id}/pdf", handler: s.handleQuoteDocument("pdf"), permission: rbac.PermQuoteRead, module: modules.Quote},
		{method: "GET", pattern: "/api/quotes/{id}/xlsx", handler: s.handleQuoteDocument("xlsx"), permission: rbac.PermQuoteRead, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes", handler: s.handleCreateQuote, permission: rbac.PermQuoteCreate, module: modules.Quote},
		{method: "PUT", pattern: "/api/quotes/{id}", handler: s.handleUpdateQuote, permission: rbac.PermQuoteUpdate, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes/{id}/confirm", handler: s.handleConfirmQuote, permission: rbac.PermQuoteUpdate, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes/{id}/submit", handler: s.handleSubmitQuote, permission: rbac.PermQuoteUpdate, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes/{id}/lost", handler: s.handleMarkQuoteLost, permission: rbac.PermQuoteUpdate, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes/{id}/revise", handler: s.handleReviseQuote, permission: rbac.PermQuoteCreate, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes/{id}/duplicate", handler: s.handleDuplicateQuote, permission: rbac.PermQuoteCreate, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes/{id}/convert", handler: s.handleConvertQuote, permission: rbac.PermOrderCreate, module: modules.Quote},
		{method: "POST", pattern: "/api/quotes/{id}/freeze", handler: s.handleFreezeQuote(), permission: rbac.PermCompanyUpdate, module: modules.Quote},

		// --- 受注 ------------------------------------------------------------
		{method: "GET", pattern: "/api/orders", handler: s.handleListOrders, permission: rbac.PermOrderRead, module: modules.Order},
		{method: "GET", pattern: "/api/orders/export", handler: s.handleExportOrders, permission: rbac.PermOrderRead, module: modules.Order},
		{method: "GET", pattern: "/api/orders/{id}", handler: s.handleGetOrder, permission: rbac.PermOrderRead, module: modules.Order},
		{method: "POST", pattern: "/api/orders", handler: s.handleCreateOrder, permission: rbac.PermOrderCreate, module: modules.Order},
		{method: "PUT", pattern: "/api/orders/{id}", handler: s.handleUpdateOrder, permission: rbac.PermOrderUpdate, module: modules.Order},
		{method: "POST", pattern: "/api/orders/{id}/cancel", handler: s.handleCancelOrder, permission: rbac.PermOrderCancel, module: modules.Order},
		// 受注から発注の下書きを作る（連携。使わない会社では口の側で断る）
		{method: "GET", pattern: "/api/orders/{id}/purchase", handler: s.handleSalesOrderForPurchase, permission: rbac.PermPurchaseOrderCreate, module: modules.Purchase},
		{method: "POST", pattern: "/api/orders/{id}/purchase", handler: s.handleCreateOrderFromSalesOrder, permission: rbac.PermPurchaseOrderCreate, module: modules.Purchase},
		// 受注の画面に「この受注から作った発注」を出す（購買を使っていなければ空で返す）
		{method: "GET", pattern: "/api/orders/{id}/purchase-orders", handler: s.handleSalesOrderPurchaseOrders, permission: rbac.PermOrderRead, module: modules.Order},
		// 営業日報と見積・受注の結び（連携。相手を見る権限は handler の中で確かめる）
		{method: "GET", pattern: "/api/orders/{id}/activities", handler: s.handleOrderActivities, permission: rbac.PermOrderRead, module: modules.Order},
		{method: "GET", pattern: "/api/quotes/{id}/activities", handler: s.handleQuoteActivities, permission: rbac.PermQuoteRead, module: modules.Quote},
		{method: "GET", pattern: "/api/sales-activities/{id}/docs", handler: s.handleActivityDocs, permission: rbac.PermSalesDailyReportRead, module: modules.SalesReport},
		{method: "GET", pattern: "/api/sales-activities/{id}/doc-candidates", handler: s.handleActivityDocCandidates, permission: rbac.PermSalesDailyReportRead, module: modules.SalesReport},
		{method: "POST", pattern: "/api/sales-activities/{id}/docs", handler: s.handleLinkActivityDoc, permission: rbac.PermSalesDailyReportWrite, module: modules.SalesReport},
		{method: "DELETE", pattern: "/api/sales-activity-docs/{id}", handler: s.handleUnlinkActivityDoc, permission: rbac.PermSalesDailyReportWrite, module: modules.SalesReport},

		// --- 受注書・注文請書 --------------------------------------------------
		{method: "POST", pattern: "/api/orders/{id}/acknowledgements", handler: s.handleIssueOrderAck, permission: rbac.PermOrderUpdate, module: modules.Order},
		{method: "GET", pattern: "/api/order-acks/{id}", handler: s.handleGetOrderAck, permission: rbac.PermOrderRead, module: modules.Order},
		{method: "GET", pattern: "/api/order-acks/{id}/pdf", handler: s.handleOrderAckDocument("pdf"), permission: rbac.PermOrderRead, module: modules.Order},
		{method: "GET", pattern: "/api/order-acks/{id}/xlsx", handler: s.handleOrderAckDocument("xlsx"), permission: rbac.PermOrderRead, module: modules.Order},
		{method: "POST", pattern: "/api/order-acks/{id}/cancel", handler: s.handleCancelOrderAck, permission: rbac.PermOrderCancel, module: modules.Order},

		// --- 納品 ------------------------------------------------------------
		{method: "GET", pattern: "/api/deliveries", handler: s.handleListDeliveries, permission: rbac.PermDeliveryRead, module: modules.Delivery},
		{method: "GET", pattern: "/api/deliveries/export", handler: s.handleExportDeliveries, permission: rbac.PermDeliveryRead, module: modules.Delivery},
		{method: "GET", pattern: "/api/deliveries/{id}", handler: s.handleGetDelivery, permission: rbac.PermDeliveryRead, module: modules.Delivery},
		{method: "GET", pattern: "/api/deliveries/{id}/pdf", handler: s.handleDeliveryDocument("pdf"), permission: rbac.PermDeliveryRead, module: modules.Delivery},
		{method: "GET", pattern: "/api/deliveries/{id}/xlsx", handler: s.handleDeliveryDocument("xlsx"), permission: rbac.PermDeliveryRead, module: modules.Delivery},
		{method: "POST", pattern: "/api/deliveries", handler: s.handleCreateDelivery, permission: rbac.PermDeliveryCreate, module: modules.Delivery},
		{method: "POST", pattern: "/api/deliveries/{id}/cancel", handler: s.handleCancelDelivery, permission: rbac.PermDeliveryCancel, module: modules.Delivery},
		{method: "POST", pattern: "/api/deliveries/{id}/freeze", handler: s.handleFreezeDelivery(), permission: rbac.PermCompanyUpdate, module: modules.Delivery},

		// --- 請求書 ----------------------------------------------------------
		{method: "GET", pattern: "/api/invoices", handler: s.handleListInvoices, permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/invoices/export", handler: s.handleExportInvoices, permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/invoices/{id}", handler: s.handleGetInvoice, permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/invoices/{id}/pdf", handler: s.handleInvoiceDocument("pdf"), permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/invoices/{id}/xlsx", handler: s.handleInvoiceDocument("xlsx"), permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/invoice-candidates", handler: s.handleInvoiceCandidates, permission: rbac.PermInvoiceCreate, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices", handler: s.handleCreateInvoice, permission: rbac.PermInvoiceCreate, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/issue", handler: s.handleIssueInvoice, permission: rbac.PermInvoiceIssue, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/submit-issue", handler: s.handleSubmitInvoiceIssue, permission: rbac.PermInvoiceCreate, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/reissue", handler: s.handleReissueInvoice, permission: rbac.PermInvoiceIssue, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/discard", handler: s.handleDiscardInvoice, permission: rbac.PermInvoiceCreate, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/cancel", handler: s.handleCancelInvoice, permission: rbac.PermInvoiceCancel, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/submit-cancel", handler: s.handleSubmitInvoiceCancel, permission: rbac.PermInvoiceCancel, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/freeze", handler: s.handleFreezeInvoice(), permission: rbac.PermCompanyUpdate, module: modules.Invoice},
		{method: "GET", pattern: "/api/invoices/{id}/creditable", handler: s.handleCreditableLines, permission: rbac.PermInvoiceIssue, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/credit-notes", handler: s.handleCreateCreditNote, permission: rbac.PermInvoiceIssue, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/credit-note-requests", handler: s.handleSubmitCreditNoteRequest, permission: rbac.PermInvoiceIssue, module: modules.Invoice},
		{method: "POST", pattern: "/api/invoices/{id}/correct", handler: s.handleCorrectInvoice, permission: rbac.PermInvoiceCreate, module: modules.Invoice},

		// --- 返還請求書（適格返還請求書。返品・値引き・割戻し） -------------------
		{method: "GET", pattern: "/api/credit-notes/{id}", handler: s.handleGetCreditNote, permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/credit-notes/{id}/pdf", handler: s.handleCreditNoteDocument("pdf"), permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/credit-notes/{id}/xlsx", handler: s.handleCreditNoteDocument("xlsx"), permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "POST", pattern: "/api/credit-notes/{id}/cancel", handler: s.handleCancelCreditNote, permission: rbac.PermInvoiceCancel, module: modules.Invoice},
		// 返品のあとの品物の扱い（在庫を動かすのは、ここだけ）
		{method: "GET", pattern: "/api/credit-notes/{id}/stock", handler: s.handleCreditStockPlan, permission: rbac.PermInvoiceRead, module: modules.Invoice},
		{method: "POST", pattern: "/api/credit-notes/{id}/stock", handler: s.handleApplyCreditStock, permission: rbac.PermInvoiceRead, module: modules.Invoice},
		// 返還請求書の申請（承認が要る設定のとき）
		{method: "GET", pattern: "/api/credit-note-requests/{id}", handler: s.handleGetCreditRequest, permission: rbac.PermInvoiceRead, module: modules.Invoice},

		// --- 入金 ------------------------------------------------------------
		{method: "GET", pattern: "/api/payments", handler: s.handleListPayments, permission: rbac.PermPaymentRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/payments/export", handler: s.handleExportPayments, permission: rbac.PermPaymentRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/payments/outstanding", handler: s.handleOutstandingInvoices, permission: rbac.PermPaymentCreate, module: modules.Invoice},
		{method: "POST", pattern: "/api/payments", handler: s.handleCreatePayment, permission: rbac.PermPaymentCreate, module: modules.Invoice},
		{method: "POST", pattern: "/api/payments/{id}/cancel", handler: s.handleCancelPayment, permission: rbac.PermPaymentDelete, module: modules.Invoice},

		// --- 領収書 ----------------------------------------------------------
		{method: "GET", pattern: "/api/payments/{id}/receipts", handler: s.handlePaymentReceipts, permission: rbac.PermPaymentRead, module: modules.Invoice},
		{method: "POST", pattern: "/api/payments/{id}/receipts", handler: s.handleIssueReceipt, permission: rbac.PermPaymentCreate, module: modules.Invoice},
		{method: "GET", pattern: "/api/receipts/{id}", handler: s.handleGetReceipt, permission: rbac.PermPaymentRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/receipts/{id}/pdf", handler: s.handleReceiptDocument("pdf"), permission: rbac.PermPaymentRead, module: modules.Invoice},
		{method: "GET", pattern: "/api/receipts/{id}/xlsx", handler: s.handleReceiptDocument("xlsx"), permission: rbac.PermPaymentRead, module: modules.Invoice},
		{method: "POST", pattern: "/api/receipts/{id}/cancel", handler: s.handleCancelReceipt, permission: rbac.PermPaymentDelete, module: modules.Invoice},

		// --- 売上集計（受注日・納品日・入金日の 3 基準） ------------------------
		// --- 定期請求（2026-09-25） ---
		// 作るのは既存の請求書。発行・承認・取消は請求書の口を使う
		{method: "GET", pattern: "/api/recurring-invoices", handler: s.handleListRecurring, permission: rbac.PermRecurringRead, module: modules.Recurring},
		{method: "GET", pattern: "/api/recurring-invoices/{id}", handler: s.handleGetRecurring, permission: rbac.PermRecurringRead, module: modules.Recurring},
		{method: "POST", pattern: "/api/recurring-invoices", handler: s.handleSaveRecurring, permission: rbac.PermRecurringWrite, module: modules.Recurring},
		{method: "PUT", pattern: "/api/recurring-invoices/{id}", handler: s.handleSaveRecurring, permission: rbac.PermRecurringWrite, module: modules.Recurring},
		{method: "POST", pattern: "/api/recurring-invoices/{id}/status", handler: s.handleSetRecurringStatus, permission: rbac.PermRecurringRun, module: modules.Recurring},
		{method: "POST", pattern: "/api/recurring-invoices/{id}/generate", handler: s.handleGenerateRecurring, permission: rbac.PermRecurringRun, module: modules.Recurring},

		// --- 営業日報（2026-09-25） ---
		// 見える範囲は業務の側で絞る（本人・部署・全社）。ここは「読めるか」だけ
		{method: "GET", pattern: "/api/sales-reports", handler: s.handleListSalesReports, permission: rbac.PermSalesDailyReportRead, module: modules.SalesReport},
		{method: "GET", pattern: "/api/sales-reports/activities", handler: s.handleSalesReportOpenActivities, permission: rbac.PermSalesDailyReportWrite, module: modules.SalesReport},
		{method: "GET", pattern: "/api/sales-reports/{id}", handler: s.handleGetSalesReport, permission: rbac.PermSalesDailyReportRead, module: modules.SalesReport},
		{method: "POST", pattern: "/api/sales-reports", handler: s.handleSaveSalesReport, permission: rbac.PermSalesDailyReportWrite, module: modules.SalesReport},
		{method: "PUT", pattern: "/api/sales-reports/{id}", handler: s.handleSaveSalesReport, permission: rbac.PermSalesDailyReportWrite, module: modules.SalesReport},
		{method: "DELETE", pattern: "/api/sales-reports/{id}", handler: s.handleDeleteSalesReport, permission: rbac.PermSalesDailyReportWrite, module: modules.SalesReport},
		{method: "POST", pattern: "/api/sales-reports/{id}/submit", handler: s.handleSubmitSalesReport, permission: rbac.PermSalesDailyReportWrite, module: modules.SalesReport},
		{method: "POST", pattern: "/api/sales-reports/{id}/review", handler: s.handleReviewSalesReport, permission: rbac.PermSalesDailyReportReview, module: modules.SalesReport},
		{method: "POST", pattern: "/api/sales-reports/{id}/return", handler: s.handleReturnSalesReport, permission: rbac.PermSalesDailyReportReview, module: modules.SalesReport},

		// --- 仕入先（2026-09-25） ---
		// 売る側の取引先（customer）とは別に持つ。同じ会社が両方を兼ねるときは結び付けるが、情報は同期しない
		{method: "GET", pattern: "/api/suppliers", handler: s.handleListSuppliers, permission: rbac.PermSupplierRead, module: modules.Supplier},
		{method: "GET", pattern: "/api/suppliers/{id}", handler: s.handleGetSupplier, permission: rbac.PermSupplierRead, module: modules.Supplier},
		{method: "POST", pattern: "/api/suppliers", handler: s.handleSaveSupplier, permission: rbac.PermSupplierCreate, module: modules.Supplier},
		{method: "PUT", pattern: "/api/suppliers/{id}", handler: s.handleSaveSupplier, permission: rbac.PermSupplierUpdate, module: modules.Supplier},
		{method: "DELETE", pattern: "/api/suppliers/{id}", handler: s.handleDeleteSupplier, permission: rbac.PermSupplierDelete, module: modules.Supplier},

		// --- 発注（2026-09-25） ---
		// 承認は既存の仕組みを通す。承認が有効な会社では、承認が終わるまで発注書を出せない
		{method: "GET", pattern: "/api/purchase-orders", handler: s.handleListPurchaseOrders, permission: rbac.PermPurchaseOrderRead, module: modules.Purchase},
		// 在庫の不足から発注の下書きを作る（連携。使わない会社では口の側で断る）
		{method: "GET", pattern: "/api/purchase-orders/stock-shortages", handler: s.handleStockShortages, permission: rbac.PermPurchaseOrderCreate, module: modules.Purchase},
		{method: "POST", pattern: "/api/purchase-orders/from-stock", handler: s.handleCreateOrdersFromStock, permission: rbac.PermPurchaseOrderCreate, module: modules.Purchase},
		{method: "GET", pattern: "/api/purchase-orders/{id}", handler: s.handleGetPurchaseOrder, permission: rbac.PermPurchaseOrderRead, module: modules.Purchase},
		{method: "POST", pattern: "/api/purchase-orders", handler: s.handleSavePurchaseOrder, permission: rbac.PermPurchaseOrderCreate, module: modules.Purchase},
		{method: "PUT", pattern: "/api/purchase-orders/{id}", handler: s.handleSavePurchaseOrder, permission: rbac.PermPurchaseOrderCreate, module: modules.Purchase},
		{method: "DELETE", pattern: "/api/purchase-orders/{id}", handler: s.handleDeletePurchaseOrder, permission: rbac.PermPurchaseOrderCreate, module: modules.Purchase},
		// 操作ごとの権限は、中でもう一度見る（申請・発行・取消はそれぞれ別の権限）
		{method: "POST", pattern: "/api/purchase-orders/{id}/action", handler: s.handlePurchaseOrderAction, permission: rbac.PermPurchaseOrderRead, module: modules.Purchase},

		// --- 入荷・検収（2026-09-25） ---
		// 検収で在庫が動く。同じ検収で二重に動かさない（stock_move の出どころが一意）
		{method: "GET", pattern: "/api/goods-receipts", handler: s.handleListGoodsReceipts, permission: rbac.PermGoodsReceiptRead, module: modules.Purchase},
		{method: "GET", pattern: "/api/goods-receipts/{id}", handler: s.handleGetGoodsReceipt, permission: rbac.PermGoodsReceiptRead, module: modules.Purchase},
		{method: "POST", pattern: "/api/goods-receipts", handler: s.handleSaveGoodsReceipt, permission: rbac.PermGoodsReceiptCreate, module: modules.Purchase},
		{method: "PUT", pattern: "/api/goods-receipts/{id}", handler: s.handleSaveGoodsReceipt, permission: rbac.PermGoodsReceiptCreate, module: modules.Purchase},
		{method: "POST", pattern: "/api/goods-receipts/{id}/action", handler: s.handleGoodsReceiptAction, permission: rbac.PermGoodsReceiptCreate, module: modules.Purchase},

		// --- 仕入・仕入返品（2026-09-25） ---
		{method: "GET", pattern: "/api/purchases", handler: s.handleListPurchases, permission: rbac.PermPurchaseRead, module: modules.Purchase},
		{method: "GET", pattern: "/api/purchases/prepare", handler: s.handlePreparePurchase, permission: rbac.PermPurchaseCreate, module: modules.Purchase},
		{method: "GET", pattern: "/api/purchases/{id}", handler: s.handleGetPurchase, permission: rbac.PermPurchaseRead, module: modules.Purchase},
		{method: "POST", pattern: "/api/purchases", handler: s.handleSavePurchase, permission: rbac.PermPurchaseCreate, module: modules.Purchase},
		{method: "PUT", pattern: "/api/purchases/{id}", handler: s.handleSavePurchase, permission: rbac.PermPurchaseCreate, module: modules.Purchase},
		{method: "DELETE", pattern: "/api/purchases/{id}", handler: s.handleDeletePurchase, permission: rbac.PermPurchaseCreate, module: modules.Purchase},
		{method: "POST", pattern: "/api/purchases/{id}/action", handler: s.handlePurchaseAction, permission: rbac.PermPurchaseRead, module: modules.Purchase},

		// --- 買掛・支払（2026-09-25） ---
		// **銀行への振込も口座引落しもしない。**払ったことを記録するだけ
		{method: "GET", pattern: "/api/payables", handler: s.handleListPayables, permission: rbac.PermPayableRead, module: modules.Purchase},
		{method: "GET", pattern: "/api/payables/open", handler: s.handleOpenPayables, permission: rbac.PermPayableRead, module: modules.Purchase},
		{method: "GET", pattern: "/api/payables/{id}", handler: s.handleGetPayable, permission: rbac.PermPayableRead, module: modules.Purchase},
		{method: "GET", pattern: "/api/supplier-payments", handler: s.handleListSupplierPayments, permission: rbac.PermPayableRead, module: modules.Purchase},
		{method: "GET", pattern: "/api/supplier-payments/{id}", handler: s.handleGetSupplierPayment, permission: rbac.PermPayableRead, module: modules.Purchase},
		{method: "POST", pattern: "/api/supplier-payments", handler: s.handleSaveSupplierPayment, permission: rbac.PermSupplierPaymentAdd, module: modules.Purchase},
		{method: "PUT", pattern: "/api/supplier-payments/{id}", handler: s.handleSaveSupplierPayment, permission: rbac.PermSupplierPaymentAdd, module: modules.Purchase},
		{method: "POST", pattern: "/api/supplier-payments/{id}/cancel", handler: s.handleCancelSupplierPayment, permission: rbac.PermSupplierPaymentDel, module: modules.Purchase},

		{method: "GET", pattern: "/api/sales/report", handler: s.handleSalesReport, permission: rbac.PermSalesReport, module: modules.Sales},
		{method: "GET", pattern: "/api/sales/report/export", handler: s.handleExportSalesReport, permission: rbac.PermSalesReport, module: modules.Sales},
		{method: "GET", pattern: "/api/sales/comparison", handler: s.handleSalesComparison, permission: rbac.PermSalesReport, module: modules.Sales},

		// --- 勤怠 ------------------------------------------------------------
		{method: "GET", pattern: "/api/attendance/today", handler: s.handleAttendanceToday, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/punch", handler: s.handleAttendancePunch, permission: rbac.PermAttendancePunch, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/month", handler: s.handleAttendanceMonth, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/month/export", handler: s.handleExportAttendanceMonth, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/team", handler: s.handleAttendanceTeam, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/team/export", handler: s.handleExportAttendanceTeam, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/corrections", handler: s.handleAttendanceCorrection, permission: rbac.PermAttendanceCorrect, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/corrections/{id}", handler: s.handleGetAttendanceCorrection, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/edit", handler: s.handleAttendanceEdit, permission: rbac.PermAttendanceEdit, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/close", handler: s.handleAttendanceCloseOverview, permission: rbac.PermAttendanceClose, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/close", handler: s.handleAttendanceClose, permission: rbac.PermAttendanceClose, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/close/diff", handler: s.handleAttendanceRecloseDiff, permission: rbac.PermAttendanceClose, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/close/payroll", handler: s.handleAttendancePayrollExported, permission: rbac.PermAttendanceClose, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/reopen", handler: s.handleAttendanceReopen, permission: rbac.PermAttendanceReclose, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/unconfirmed", handler: s.handleAttendanceUnconfirmed, permission: rbac.PermAttendanceEdit, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/unconfirmed/mark", handler: s.handleAttendanceMarkDays, permission: rbac.PermAttendanceEdit, module: modules.Attendance},
		// --- 勤務の型（社員ごとの勤務の設定・シフト・設定の変更の反映） ---
		{method: "GET", pattern: "/api/attendance/patterns", handler: s.handleAttendancePatterns, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/patterns", handler: s.handleCreateAttendancePattern, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "PATCH", pattern: "/api/attendance/patterns/{id}", handler: s.handleUpdateAttendancePattern, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/patterns/{id}/versions", handler: s.handleAddAttendancePatternVersion, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/pattern-assignments", handler: s.handleAddAttendanceAssignment, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "PATCH", pattern: "/api/attendance/pattern-assignments/{id}", handler: s.handleEndAttendanceAssignment, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "DELETE", pattern: "/api/attendance/pattern-assignments/{id}", handler: s.handleDeleteAttendanceAssignment, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/pattern", handler: s.handleAttendancePatternFor, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/shifts", handler: s.handleAttendanceShifts, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "PUT", pattern: "/api/attendance/shifts", handler: s.handleSaveAttendanceShifts, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/pending", handler: s.handleAttendancePending, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/pending/apply", handler: s.handleApplyAttendancePending, permission: rbac.PermAttendanceSetting, module: modules.Attendance},

		// --- 清算期間・対象期間（フレックス・変形労働時間制） ---
		{method: "GET", pattern: "/api/attendance/work-system/periods", handler: s.handleWorkSystemPeriods, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/work-system/periods", handler: s.handleSaveWorkSystemPeriod, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/work-system/periods/{id}/check", handler: s.handleCheckWorkSystemPeriod, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/work-system/periods/{id}/fix", handler: s.handleFixWorkSystemPeriod, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "POST", pattern: "/api/attendance/work-system/periods/{id}/cancel", handler: s.handleCancelWorkSystemPeriod, permission: rbac.PermAttendanceWorkSystem, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/locations", handler: s.handleAttendanceLocations, permission: rbac.PermAttendanceLocation, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/settings", handler: s.handleGetAttendanceSettings, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "PUT", pattern: "/api/attendance/settings", handler: s.handleUpdateAttendanceSettings, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/calendar", handler: s.handleAttendanceCalendar, permission: rbac.PermAttendanceRead, module: modules.Attendance},
		{method: "PUT", pattern: "/api/attendance/calendar", handler: s.handleSaveAttendanceCalendar, permission: rbac.PermAttendanceSetting, module: modules.Attendance},
		{method: "GET", pattern: "/api/attendance/holidays", handler: s.handleNationalHolidays, permission: rbac.PermAttendanceSetting, module: modules.Attendance},

		// --- 休暇 ------------------------------------------------------------
		{method: "GET", pattern: "/api/leave/types", handler: s.handleLeaveTypes, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "POST", pattern: "/api/leave/types", handler: s.handleSaveLeaveType, permission: rbac.PermLeaveManage, module: modules.Leave},
		{method: "PATCH", pattern: "/api/leave/types/{id}", handler: s.handleSaveLeaveType, permission: rbac.PermLeaveManage, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/summary", handler: s.handleLeaveSummary, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "POST", pattern: "/api/leave/preview", handler: s.handleLeavePreview, permission: rbac.PermLeaveRequest, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/requests", handler: s.handleListLeaveRequests, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/requests/{id}", handler: s.handleGetLeaveRequest, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "POST", pattern: "/api/leave/requests", handler: s.handleCreateLeaveRequest, permission: rbac.PermLeaveRequest, module: modules.Leave},
		{method: "POST", pattern: "/api/leave/requests/{id}/withdraw", handler: s.handleWithdrawLeaveRequest, permission: rbac.PermLeaveRequest, module: modules.Leave},
		// 取消は本人（申請の権限）または管理者（付与の権限）。どちらかをハンドラで確かめる
		{method: "POST", pattern: "/api/leave/requests/{id}/cancel", handler: s.handleCancelLeaveRequest, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/grants", handler: s.handleListLeaveGrants, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "POST", pattern: "/api/leave/grants", handler: s.handleCreateLeaveGrant, permission: rbac.PermLeaveManage, module: modules.Leave},
		{method: "POST", pattern: "/api/leave/grants/{id}/cancel", handler: s.handleCancelLeaveGrant, permission: rbac.PermLeaveManage, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/proposals", handler: s.handleLeaveProposals, permission: rbac.PermLeaveManage, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/mandatory", handler: s.handleLeaveMandatory, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/overview", handler: s.handleLeaveOverview, permission: rbac.PermLeaveRead, module: modules.Leave},
		{method: "GET", pattern: "/api/leave/ledger/export", handler: s.handleExportLeaveLedger, permission: rbac.PermLeaveManage, module: modules.Leave},
		{method: "PUT", pattern: "/api/leave/work-pattern/{id}", handler: s.handleSetWorkPattern, permission: rbac.PermLeaveManage, module: modules.Leave},

		// --- 予定・会議室 ------------------------------------------------------
		{method: "GET", pattern: "/api/schedule/events", handler: s.handleListEvents, permission: rbac.PermScheduleRead, module: modules.Schedule},
		{method: "GET", pattern: "/api/schedule/events/{id}", handler: s.handleGetEvent, permission: rbac.PermScheduleRead, module: modules.Schedule},
		{method: "POST", pattern: "/api/schedule/events", handler: s.handleSaveEvent, permission: rbac.PermScheduleCreate, module: modules.Schedule},
		{method: "PUT", pattern: "/api/schedule/events/{id}", handler: s.handleSaveEvent, permission: rbac.PermScheduleCreate, module: modules.Schedule},
		{method: "DELETE", pattern: "/api/schedule/events/{id}", handler: s.handleDeleteEvent, permission: rbac.PermScheduleCreate, module: modules.Schedule},
		{method: "GET", pattern: "/api/schedule/people", handler: s.handleSchedulePeople, permission: rbac.PermScheduleRead, module: modules.Schedule},
		// 予定の代理。付ける・変える・取り消すのは持ち主（ログイン中の人）だけ（ハンドラで確かめる）。
		// 取り消しは持ち主か、全員の代理を管理する人（schedule.delegation:manage）。全員の一覧はその権限の人だけ
		{method: "GET", pattern: "/api/schedule/delegations", handler: s.handleListScheduleDelegations, permission: rbac.PermScheduleRead, module: modules.Schedule},
		{method: "GET", pattern: "/api/schedule/delegations/candidates", handler: s.handleScheduleDelegationCandidates, permission: rbac.PermScheduleRead, module: modules.Schedule},
		{method: "GET", pattern: "/api/schedule/delegations/all", handler: s.handleListAllScheduleDelegations, permission: rbac.PermScheduleDelegationManage, module: modules.Schedule},
		{method: "POST", pattern: "/api/schedule/delegations", handler: s.handleGrantScheduleDelegation, permission: rbac.PermScheduleRead, module: modules.Schedule},
		{method: "PUT", pattern: "/api/schedule/delegations/{id}", handler: s.handleUpdateScheduleDelegation, permission: rbac.PermScheduleRead, module: modules.Schedule},
		{method: "DELETE", pattern: "/api/schedule/delegations/{id}", handler: s.handleRevokeScheduleDelegation, permission: rbac.PermScheduleRead, module: modules.Schedule},
		{method: "GET", pattern: "/api/rooms", handler: s.handleListRooms, permission: rbac.PermScheduleRead, module: modules.Room},
		{method: "POST", pattern: "/api/rooms", handler: s.handleSaveRoom, permission: rbac.PermRoomManage, module: modules.Room},
		{method: "PATCH", pattern: "/api/rooms/{id}", handler: s.handleSaveRoom, permission: rbac.PermRoomManage, module: modules.Room},
		{method: "DELETE", pattern: "/api/rooms/{id}", handler: s.handleDeleteRoom, permission: rbac.PermRoomManage, module: modules.Room},

		// --- 社内掲示板 --------------------------------------------------------
		{method: "GET", pattern: "/api/board/posts", handler: s.handleListPosts, permission: rbac.PermBoardRead, module: modules.Board},
		{method: "GET", pattern: "/api/board/posts/{id}", handler: s.handleGetPost, permission: rbac.PermBoardRead, module: modules.Board},
		{method: "GET", pattern: "/api/board/posts/{id}/readers", handler: s.handlePostReaders, permission: rbac.PermBoardRead, module: modules.Board},
		{method: "POST", pattern: "/api/board/posts", handler: s.handleSavePost, permission: rbac.PermBoardCreate, module: modules.Board},
		{method: "PUT", pattern: "/api/board/posts/{id}", handler: s.handleSavePost, permission: rbac.PermBoardCreate, module: modules.Board},
		{method: "DELETE", pattern: "/api/board/posts/{id}", handler: s.handleDeletePost, permission: rbac.PermBoardCreate, module: modules.Board},

		// --- 案件・工程 --------------------------------------------------------
		{method: "GET", pattern: "/api/projects", handler: s.handleListProjects, permission: rbac.PermProjectRead, module: modules.Project},
		{method: "GET", pattern: "/api/projects/order-options", handler: s.handleProjectOrderOptions, permission: rbac.PermProjectCreate, module: modules.Project},
		{method: "POST", pattern: "/api/projects", handler: s.handleCreateProject, permission: rbac.PermProjectCreate, module: modules.Project},
		{method: "GET", pattern: "/api/projects/{id}", handler: s.handleGetProject, permission: rbac.PermProjectRead, module: modules.Project},
		{method: "PUT", pattern: "/api/projects/{id}", handler: s.handleUpdateProject, permission: rbac.PermProjectUpdate, module: modules.Project},
		{method: "DELETE", pattern: "/api/projects/{id}", handler: s.handleDeleteProject, permission: rbac.PermProjectDelete, module: modules.Project},
		{method: "GET", pattern: "/api/projects/{id}/order-lines", handler: s.handleProjectOrderLines, permission: rbac.PermProjectRead, module: modules.Project},
		{method: "GET", pattern: "/api/projects/{id}/tasks", handler: s.handleListTasks, permission: rbac.PermTaskRead, module: modules.Process},
		{method: "POST", pattern: "/api/projects/{id}/tasks", handler: s.handleSaveTask, permission: rbac.PermTaskUpdate, module: modules.Process},
		{method: "PUT", pattern: "/api/projects/{id}/tasks/{taskId}", handler: s.handleSaveTask, permission: rbac.PermTaskUpdate, module: modules.Process},
		{method: "DELETE", pattern: "/api/projects/{id}/tasks/{taskId}", handler: s.handleDeleteTask, permission: rbac.PermTaskUpdate, module: modules.Process},
		{method: "GET", pattern: "/api/process/gantt", handler: s.handleGantt, permission: rbac.PermTaskRead, module: modules.Process},

		// --- 原価・作業の記録 --------------------------------------------------
		{method: "GET", pattern: "/api/projects/{id}/cost", handler: s.handleProjectCost, permission: rbac.PermCostRead, module: modules.Cost},
		{method: "GET", pattern: "/api/projects/{id}/work-logs", handler: s.handleProjectWorkLogs, permission: rbac.PermCostRead, module: modules.Cost},
		{method: "POST", pattern: "/api/projects/{id}/cost-entries", handler: s.handleCreateCostEntry, permission: rbac.PermCostEntry, module: modules.Cost},
		{method: "DELETE", pattern: "/api/projects/{id}/cost-entries/{entryId}", handler: s.handleDeleteCostEntry, permission: rbac.PermCostEntry, module: modules.Cost},
		{method: "GET", pattern: "/api/cost/summary", handler: s.handleCostSummary, permission: rbac.PermCostRead, module: modules.Cost},
		{method: "GET", pattern: "/api/cost/settings", handler: s.handleGetCostSettings, permission: rbac.PermCostRead, module: modules.Cost},
		{method: "PUT", pattern: "/api/cost/settings", handler: s.handleUpdateCostSettings, permission: rbac.PermLaborRate, module: modules.Cost},
		{method: "GET", pattern: "/api/cost/rates", handler: s.handleListLaborRates, permission: rbac.PermLaborRate, module: modules.Cost},
		{method: "POST", pattern: "/api/cost/rates", handler: s.handleSaveLaborRate, permission: rbac.PermLaborRate, module: modules.Cost},
		{method: "DELETE", pattern: "/api/cost/rates/{id}", handler: s.handleDeleteLaborRate, permission: rbac.PermLaborRate, module: modules.Cost},
		{method: "GET", pattern: "/api/work-logs/day", handler: s.handleWorkLogDay, permission: rbac.PermWorkLog, module: modules.Cost},
		{method: "GET", pattern: "/api/work-logs/team", handler: s.handleWorkLogTeam, permission: rbac.PermWorkLog, module: modules.Cost},
		// 勤怠と案件の作業時間の突き合わせ（連携。原価へは足さない）
		{method: "GET", pattern: "/api/cost/attendance", handler: s.handleAttendanceCompare, permission: rbac.PermCostRead, module: modules.Cost},
		{method: "GET", pattern: "/api/work-logs", handler: s.handleListWorkLogs, permission: rbac.PermWorkLog, module: modules.Cost},
		{method: "POST", pattern: "/api/work-logs", handler: s.handleCreateWorkLog, permission: rbac.PermWorkLog, module: modules.Cost},
		{method: "DELETE", pattern: "/api/work-logs/{id}", handler: s.handleDeleteWorkLog, permission: rbac.PermWorkLog, module: modules.Cost},

		// --- 在庫 --------------------------------------------------------------
		{method: "GET", pattern: "/api/items", handler: s.handleListItems, permission: rbac.PermItemRead, module: modules.Inventory},
		{method: "POST", pattern: "/api/items", handler: s.handleSaveItem, permission: rbac.PermItemManage, module: modules.Inventory},
		{method: "GET", pattern: "/api/items/{id}", handler: s.handleGetItem, permission: rbac.PermItemRead, module: modules.Inventory},
		{method: "PUT", pattern: "/api/items/{id}", handler: s.handleSaveItem, permission: rbac.PermItemManage, module: modules.Inventory},
		{method: "GET", pattern: "/api/stock/moves", handler: s.handleListMoves, permission: rbac.PermItemRead, module: modules.Inventory},
		{method: "POST", pattern: "/api/stock/moves", handler: s.handleCreateMove, permission: rbac.PermStockMove, module: modules.Inventory},
		{method: "POST", pattern: "/api/stock/moves/{id}/cancel", handler: s.handleCancelMove, permission: rbac.PermStockMove, module: modules.Inventory},
		{method: "GET", pattern: "/api/stock/allocations", handler: s.handleListAllocations, permission: rbac.PermItemRead, module: modules.Inventory},
		{method: "POST", pattern: "/api/stock/allocations", handler: s.handleCreateAllocation, permission: rbac.PermStockMove, module: modules.Inventory},
		{method: "POST", pattern: "/api/stock/allocations/{id}/release", handler: s.handleReleaseAllocation, permission: rbac.PermStockMove, module: modules.Inventory},
		{method: "GET", pattern: "/api/stock/adjustments", handler: s.handleListAdjustments, permission: rbac.PermItemRead, module: modules.Inventory},
		{method: "POST", pattern: "/api/stock/adjustments", handler: s.handleCreateAdjustment, permission: rbac.PermStockAdjust, module: modules.Inventory},

		// --- 経費 --------------------------------------------------------------
		{method: "GET", pattern: "/api/expenses", handler: s.handleListExpenses, permission: rbac.PermExpenseRead, module: modules.Expense},
		{method: "POST", pattern: "/api/expenses", handler: s.handleSaveExpense, permission: rbac.PermExpenseCreate, module: modules.Expense},
		{method: "POST", pattern: "/api/expenses/settle", handler: s.handleSettleExpenses, permission: rbac.PermExpenseSettle, module: modules.Expense},
		{method: "GET", pattern: "/api/expenses/{id}", handler: s.handleGetExpense, permission: rbac.PermExpenseRead, module: modules.Expense},
		{method: "PUT", pattern: "/api/expenses/{id}", handler: s.handleSaveExpense, permission: rbac.PermExpenseCreate, module: modules.Expense},
		{method: "DELETE", pattern: "/api/expenses/{id}", handler: s.handleDeleteExpense, permission: rbac.PermExpenseCreate, module: modules.Expense},
		{method: "POST", pattern: "/api/expenses/{id}/submit", handler: s.handleSubmitExpense, permission: rbac.PermExpenseCreate, module: modules.Expense},
		{method: "POST", pattern: "/api/expenses/{id}/withdraw", handler: s.handleWithdrawExpense, permission: rbac.PermExpenseCreate, module: modules.Expense},
		{method: "POST", pattern: "/api/expenses/{id}/unsettle", handler: s.handleUnsettleExpense, permission: rbac.PermExpenseSettle, module: modules.Expense},

		// --- 備品 --------------------------------------------------------------
		{method: "GET", pattern: "/api/equipment", handler: s.handleListEquipment, permission: rbac.PermEquipmentRead, module: modules.Equipment},
		{method: "POST", pattern: "/api/equipment", handler: s.handleSaveEquipment, permission: rbac.PermEquipmentManage, module: modules.Equipment},
		{method: "GET", pattern: "/api/equipment/{id}", handler: s.handleGetEquipment, permission: rbac.PermEquipmentRead, module: modules.Equipment},
		{method: "PUT", pattern: "/api/equipment/{id}", handler: s.handleSaveEquipment, permission: rbac.PermEquipmentManage, module: modules.Equipment},
		{method: "DELETE", pattern: "/api/equipment/{id}", handler: s.handleDeleteEquipment, permission: rbac.PermEquipmentManage, module: modules.Equipment},
		{method: "POST", pattern: "/api/equipment/{id}/lend", handler: s.handleLendEquipment, permission: rbac.PermEquipmentLoan, module: modules.Equipment},
		{method: "POST", pattern: "/api/equipment/{id}/inspections", handler: s.handleInspectEquipment, permission: rbac.PermEquipmentManage, module: modules.Equipment},
		{method: "GET", pattern: "/api/equipment-loans", handler: s.handleListEquipmentLoans, permission: rbac.PermEquipmentRead, module: modules.Equipment},
		{method: "POST", pattern: "/api/equipment-loans/{id}/return", handler: s.handleReturnEquipment, permission: rbac.PermEquipmentLoan, module: modules.Equipment},

		// --- 車両（予約は予定の API で vehicle_id を指定する） -------------------
		{method: "GET", pattern: "/api/vehicles", handler: s.handleListVehicles, permission: rbac.PermVehicleRead, module: modules.Vehicle},
		{method: "POST", pattern: "/api/vehicles", handler: s.handleSaveVehicle, permission: rbac.PermVehicleManage, module: modules.Vehicle},
		{method: "GET", pattern: "/api/vehicles/{id}", handler: s.handleGetVehicle, permission: rbac.PermVehicleRead, module: modules.Vehicle},
		{method: "PUT", pattern: "/api/vehicles/{id}", handler: s.handleSaveVehicle, permission: rbac.PermVehicleManage, module: modules.Vehicle},
		{method: "DELETE", pattern: "/api/vehicles/{id}", handler: s.handleDeleteVehicle, permission: rbac.PermVehicleManage, module: modules.Vehicle},
		{method: "POST", pattern: "/api/vehicles/{id}/logs", handler: s.handleAddVehicleLog, permission: rbac.PermVehicleUse, module: modules.Vehicle},
		{method: "DELETE", pattern: "/api/vehicles/{id}/logs/{logId}", handler: s.handleDeleteVehicleLog, permission: rbac.PermVehicleManage, module: modules.Vehicle},

		// --- クレーム ----------------------------------------------------------
		{method: "GET", pattern: "/api/claims", handler: s.handleListClaims, permission: rbac.PermClaimRead, module: modules.Claim},
		{method: "POST", pattern: "/api/claims", handler: s.handleSaveClaim, permission: rbac.PermClaimCreate, module: modules.Claim},
		{method: "GET", pattern: "/api/claims/{id}", handler: s.handleGetClaim, permission: rbac.PermClaimRead, module: modules.Claim},
		{method: "PUT", pattern: "/api/claims/{id}", handler: s.handleSaveClaim, permission: rbac.PermClaimUpdate, module: modules.Claim},
		{method: "DELETE", pattern: "/api/claims/{id}", handler: s.handleDeleteClaim, permission: rbac.PermClaimDelete, module: modules.Claim},
		{method: "POST", pattern: "/api/claims/{id}/actions", handler: s.handleAddClaimAction, permission: rbac.PermClaimUpdate, module: modules.Claim},
		// クレームから返品・返還請求へ（連携。請求書を見る権限は handler の中で確かめる）
		{method: "GET", pattern: "/api/claims/{id}/credits", handler: s.handleClaimCredits, permission: rbac.PermClaimRead, module: modules.Claim},

		// --- 期限通知 ----------------------------------------------------------
		{method: "GET", pattern: "/api/deadlines", handler: s.handleListDeadlines, permission: rbac.PermDeadlineRead, module: modules.Deadline},
		{method: "POST", pattern: "/api/deadlines/scan", handler: s.handleDeadlineScan, permission: rbac.PermDeadlineManage, module: modules.Deadline},
		{method: "GET", pattern: "/api/deadlines/rules", handler: s.handleDeadlineRules, permission: rbac.PermDeadlineManage, module: modules.Deadline},
		{method: "PUT", pattern: "/api/deadlines/rules/{source}", handler: s.handleUpdateDeadlineRule, permission: rbac.PermDeadlineManage, module: modules.Deadline},
		{method: "POST", pattern: "/api/deadlines/{id}/done", handler: s.deadlineAction("done"), permission: rbac.PermDeadlineRead, module: modules.Deadline},
		{method: "POST", pattern: "/api/deadlines/{id}/snooze", handler: s.deadlineAction("snooze"), permission: rbac.PermDeadlineRead, module: modules.Deadline},
		{method: "POST", pattern: "/api/deadlines/{id}/reopen", handler: s.deadlineAction("reopen"), permission: rbac.PermDeadlineRead, module: modules.Deadline},
		// 一覧に出す「予定にも表示」の状態（一覧と同じ条件でまとめて返す）
		{method: "GET", pattern: "/api/deadlines/links", handler: s.handleDeadlineLinks, permission: rbac.PermDeadlineRead, module: modules.Deadline},
		// 期限を予定にも表示する／外す（連携。使わない設定なら中で断る）
		{method: "POST", pattern: "/api/deadlines/{id}/schedule", handler: s.handleDeadlineToSchedule, permission: rbac.PermScheduleCreate, module: modules.Deadline},
		{method: "DELETE", pattern: "/api/deadlines/{id}/schedule", handler: s.handleDeadlineFromSchedule, permission: rbac.PermScheduleCreate, module: modules.Deadline},

		// --- 資金繰り（売掛の入金予定と買掛の支払予定。2026-09-25） ---
		// 売る側と買う側のどちらか一方しか見られない人もいるので、
		// 必要な権限はハンドラの中で確かめる（請求書を見る権限か、買掛を見る権限のどちらか）。
		// **新しい記録は作らない**（既存の伝票を読んで並べるだけ）
		{method: "GET", pattern: "/api/cashflow", handler: s.handleCashflow, permission: permAuthenticatedOnly},
		{method: "GET", pattern: "/api/cashflow/detail", handler: s.handleCashflowDetail, permission: permAuthenticatedOnly},

		// --- 業務のつながり（連携の設定。2026-09-25） ---
		// 会社ごとに、どの連携を使うか・作成の画面で最初からチェックを入れるかを決める
		{method: "GET", pattern: "/api/integrations", handler: s.handleListIntegrations, permission: rbac.PermSettingRead},
		// どの連携を使う会社かは、画面が選択肢を出すかどうかを決めるためにだれでも要る（名前と状態だけ）
		{method: "GET", pattern: "/api/integrations/active", handler: s.handleActiveIntegrations, permission: permAuthenticatedOnly},
		{method: "PUT", pattern: "/api/integrations/{code}", handler: s.handleUpdateIntegration, permission: rbac.PermSettingUpdate},

		// --- 案件・工程・在庫・経費・備品・車両・クレーム・期限の CSV / Excel 出力と経費の月ごとの集計 -------
		// 一覧と同じ権限・同じ条件・同じ見られる範囲で書き出す（handlers_ops_export.go）
		{method: "GET", pattern: "/api/projects/export", handler: s.handleExportProjects, permission: rbac.PermProjectRead, module: modules.Project},
		{method: "GET", pattern: "/api/process/gantt/export", handler: s.handleExportTasks, permission: rbac.PermTaskRead, module: modules.Process},
		{method: "GET", pattern: "/api/work-logs/export", handler: s.handleExportWorkLogs, permission: rbac.PermWorkLog, module: modules.Cost},
		{method: "GET", pattern: "/api/items/export", handler: s.handleExportItems, permission: rbac.PermItemRead, module: modules.Inventory},
		{method: "GET", pattern: "/api/stock/moves/export", handler: s.handleExportMoves, permission: rbac.PermItemRead, module: modules.Inventory},
		{method: "GET", pattern: "/api/expenses/export", handler: s.handleExportExpenses, permission: rbac.PermExpenseRead, module: modules.Expense},
		{method: "GET", pattern: "/api/expenses/summary", handler: s.handleExpenseSummary, permission: rbac.PermExpenseRead, module: modules.Expense},
		{method: "GET", pattern: "/api/expenses/summary/export", handler: s.handleExportExpenseSummary, permission: rbac.PermExpenseRead, module: modules.Expense},
		{method: "GET", pattern: "/api/equipment/export", handler: s.handleExportEquipment, permission: rbac.PermEquipmentRead, module: modules.Equipment},
		{method: "GET", pattern: "/api/equipment-loans/export", handler: s.handleExportEquipmentLoans, permission: rbac.PermEquipmentRead, module: modules.Equipment},
		{method: "GET", pattern: "/api/vehicles/export", handler: s.handleExportVehicles, permission: rbac.PermVehicleRead, module: modules.Vehicle},
		{method: "GET", pattern: "/api/vehicles/logs/export", handler: s.handleExportVehicleLogs, permission: rbac.PermVehicleRead, module: modules.Vehicle},
		{method: "GET", pattern: "/api/claims/export", handler: s.handleExportClaims, permission: rbac.PermClaimRead, module: modules.Claim},
		{method: "GET", pattern: "/api/deadlines/export", handler: s.handleExportDeadlines, permission: rbac.PermDeadlineRead, module: modules.Deadline},

		// --- 選択肢（名前だけ。担当者・お客様を選ぶ欄に使う） -------------------
		{method: "GET", pattern: "/api/pick/employees", handler: s.handlePickEmployees, permission: permAuthenticatedOnly},
		{method: "GET", pattern: "/api/pick/customers", handler: s.handlePickCustomers, permission: permAuthenticatedOnly},

		// --- CSV / Excel 出力 ----------------------------------------------
		{method: "GET", pattern: "/api/employees/export", handler: s.handleExportEmployees, permission: rbac.PermEmployeeRead, module: modules.Employee},
		{method: "GET", pattern: "/api/departments/export", handler: s.handleExportDepartments, permission: rbac.PermDepartmentRead},
		{method: "GET", pattern: "/api/audit-logs/export", handler: s.handleExportAuditLogs, permission: rbac.PermAuditRead, wholeCompany: true},
		{method: "GET", pattern: "/api/approvals/export", handler: s.handleExportApprovals, permission: rbac.PermApprovalRead},

		// --- 全データの持ち出し（範囲で絞れないため、見える範囲が「全社」の人だけ） --------------------
		{method: "GET", pattern: "/api/export/all", handler: s.handleExportAll, permission: rbac.PermExportAll, wholeCompany: true},
		// 帳票の PDF のまとめての書き出し（全データの書き出しと同じ権限・範囲）
		{method: "GET", pattern: "/api/export/documents", handler: s.handleExportDocuments, permission: rbac.PermExportAll, wholeCompany: true},

		// --- お試し用データ -------------------------------------------------
		// 前からある保存先の変更の口（画面は PUT /api/backups/destination を使う）
		{method: "PUT", pattern: "/api/backups/settings", handler: s.handleUpdateBackupSettings, permission: rbac.PermSettingUpdate, wholeCompany: true},
		{method: "PUT", pattern: "/api/backups/protection", handler: s.handleUpdateBackupProtection, permission: rbac.PermSettingUpdate},
		{method: "POST", pattern: "/api/backups/health-check", handler: s.handleCheckBackupHealth, permission: rbac.PermBackupRead, wholeCompany: true},
		// 世代を残す決まり（見積もりを見たうえで決める。隣のバックアップの設定と同じ権限）
		{method: "PUT", pattern: "/api/backups/retention", handler: s.handleUpdateBackupRetention, permission: rbac.PermSettingUpdate},
		// 復旧の合言葉が台の外にあるか（見るだけ。合言葉は返さない）と、台の外へ取り出す。
		// 取り出しは、**復元できる人＋直前の再認証＋操作の記録**（handlers_backup_settings.go）
		{method: "GET", pattern: "/api/backups/recovery-secret", handler: s.handleRecoverySecretEscrow, permission: rbac.PermBackupRead, wholeCompany: true},
		{method: "POST", pattern: "/api/backups/recovery-secret", handler: s.handleExportRecoverySecret, permission: rbac.PermBackupRestore, wholeCompany: true},

		{method: "GET", pattern: "/api/demo", handler: s.handleDemoStatus, permission: rbac.PermDemoManage, wholeCompany: true},
		{method: "POST", pattern: "/api/demo", handler: s.handleInstallDemo, permission: rbac.PermDemoManage, wholeCompany: true},
		{method: "DELETE", pattern: "/api/demo", handler: s.handleRemoveDemo, permission: rbac.PermDemoManage, wholeCompany: true},
	}, s.companyBrandRoutes()...)
}
