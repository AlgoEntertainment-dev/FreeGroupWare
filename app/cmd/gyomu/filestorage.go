package main

// ファイルの置き場: 業務データの場所の attachments・shared-documents・mail-attachments のフォルダ
// （これまでと同じ置き方・名前）。容量の上限なし（使用量は管理者に見せる）。
//
// gyomu storage-reconcile: 置き場の一覧と記録（stored_file）を照らし合わせ、合わないものを報告する（何も消さない・直さない）。

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"gyomu/app/internal/config"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
)

// openFileStore は、業務データの場所のフォルダの置き場を作る。
func openFileStore(cfg config.Config) (filestore.Store, error) {
	return filestore.NewLocal(map[string]string{
		storagequota.CategoryAttachments:     cfg.AttachmentDir(),
		storagequota.CategorySharedDocuments: cfg.SharedDocumentDir(),
		storagequota.CategoryMailAttachments: cfg.MailAttachmentDir(),
	})
}

// newFileStorage は、ファイルの置き場と、置いたファイルの記録・使用量をまとめる。
func newFileStorage(cfg config.Config, db *store.DB) (*storagequota.Service, error) {
	st, err := openFileStore(cfg)
	if err != nil {
		return nil, err
	}
	return storagequota.New(storagequota.Options{DB: db, Store: st}), nil
}

// logFileStorage は、ファイルの置き場を起動のログに出す。
func logFileStorage(cfg config.Config) {
	slog.Info("ファイルの置き場: 業務データの場所のフォルダ", "attachments", cfg.AttachmentDir(),
		"shared_documents", cfg.SharedDocumentDir(), "mail_attachments", cfg.MailAttachmentDir())
}

// runStorageReconcile は、置き場の一覧と記録を照らし合わせて報告する（何も消さない・直さない）。
//
//	gyomu storage-reconcile [-config <設定ファイル>] [-limit <数>]
//
// 終了コード: 0 合っている・3 合わないものがある・1 確かめられない・2 使い方の誤り。
// 動いているアプリの DB を読むだけで開く（マイグレーションはしない）。
func runStorageReconcile(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage-reconcile", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "設定ファイルの場所")
	limit := fs.Int("limit", 200, "合わないものを、種類ごとに並べる最大の数")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, format+"\n", a...)
		return 1
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return fail("設定を読めません: %v", err)
	}
	ctx := context.Background()
	if _, err := resolveDataPlace(ctx, &cfg, true); err != nil {
		return fail("業務データの保存場所を確かめられません: %v", err)
	}
	dbPath := cfg.DatabasePath()
	if fi, err := os.Stat(dbPath); err != nil || fi.IsDir() {
		return fail("データベース（%s）がありません", dbPath)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return fail("データベースを開けません: %v", err)
	}
	defer func() { _ = db.Close() }()
	if v, err := db.SchemaVersion(ctx); err != nil || v < 40 {
		return fail("置いたファイルの記録（マイグレーション 0040）がまだ無いデータベースです。新しい版のアプリを 1 回起動してから確かめてください")
	}
	st, err := openFileStore(cfg)
	if err != nil {
		return fail("ファイルの置き場を用意できません: %v", err)
	}
	svc := storagequota.New(storagequota.Options{DB: db, Store: st})
	rep, err := svc.Reconcile(ctx, *limit)
	if err != nil {
		return fail("照らし合わせができませんでした: %v", err)
	}
	printReconcile(stdout, rep)
	if rep.OK() {
		return 0
	}
	return 3
}

// printReconcile は、照らし合わせの結果を出す（管理者向け。置き場の中の場所もそのまま出す）。
func printReconcile(w io.Writer, rep *storagequota.ReconcileReport) {
	fmt.Fprintf(w, "置いたファイルの照らし合わせ（置き場: %s・%s）\n", rep.StoreKind, rep.CheckedAt)
	fmt.Fprintf(w, "  記録 %d 件・置き場 %d 件\n", rep.Records, rep.Objects)
	section := func(title string, count int, items []storagequota.ReconcileItem, line func(storagequota.ReconcileItem) string) {
		fmt.Fprintf(w, "  %s: %d 件\n", title, count)
		for _, it := range items {
			fmt.Fprintf(w, "    - %s\n", line(it))
		}
		if count > len(items) {
			fmt.Fprintf(w, "    …ほか %d 件（-limit で増やせます）\n", count-len(items))
		}
	}
	section("置き場に無いファイル（記録だけある）", rep.MissingCount, rep.Missing, func(it storagequota.ReconcileItem) string {
		return fmt.Sprintf("%s（記録 %d バイト・持ち主 %s #%d）", it.Key, it.RecordedSize, it.OwnerKind, it.OwnerID)
	})
	section("記録の無いファイル（置き場だけにある・完全に消した記録のもの）", rep.OrphanCount, rep.Orphans, func(it storagequota.ReconcileItem) string {
		return fmt.Sprintf("%s（%d バイト）", it.Key, it.ActualSize)
	})
	section("大きさが記録と違うファイル", rep.SizeMismatchCount, rep.SizeMismatch, func(it storagequota.ReconcileItem) string {
		return fmt.Sprintf("%s（記録 %d・置き場 %d バイト・持ち主 %s #%d）", it.Key, it.RecordedSize, it.ActualSize, it.OwnerKind, it.OwnerID)
	})
	if rep.OK() {
		fmt.Fprintln(w, "  合わないものはありません。")
		return
	}
	fmt.Fprintln(w, "  （自動では消しません・直しません。合わないものは、管理者が確かめてください）")
}
