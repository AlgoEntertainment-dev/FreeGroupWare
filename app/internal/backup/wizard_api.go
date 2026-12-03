package backup

// 復元の案内・保存先の画面・はじめての起動が使う小さな口。

import (
	"context"
	"path/filepath"

	"gyomu/app/internal/store"
)

// StoreFolderName は、保存先の中の世代の置き場のフォルダの名前（はじめての起動で、利用者がこのフォルダそのものを選んだときは、ひとつ上を使う）。
const StoreFolderName = storeDirName

// IsGenerationName は、世代の名前（backup-….gen など）か。
func IsGenerationName(name string) bool { return isGenName(name) }

// VerifyPendingDatabase は、準備した復元の作業領域のデータベースを開いて、整合性（integrity_check）を確かめる（置く前の最後の確かめ）。
func VerifyPendingDatabase(ctx context.Context, dataDir string) error {
	p := filepath.Join(dataDir, pendingDirName, filepath.FromSlash(dbEntryName))
	if !isFile(p) {
		return &Error{Kind: KindBroken, Place: PlaceData, Message: "復元の作業領域に、データベースがありません。",
			Remedy: "準備を取り消して、もう一度準備してください。"}
	}
	if _, err := store.VerifyCopy(ctx, p); err != nil {
		return &Error{Kind: KindBroken, Message: "復元の作業領域のデータベースを確かめると、問題がありました（" + err.Error() + "）。",
			Remedy: "ほかのバックアップ（外付けの媒体に保管したものなど）から戻してください。"}
	}
	return nil
}

// RestoreComparison は、置いたあとに記録と比べて一致したもの（件数・ファイルの数。画面の「件数・ファイルを比べる」に出す）。
type RestoreComparison struct {
	// Tables・Rows は、比べた表の数と、その件数の合計
	Tables int   `json:"tables"`
	Rows   int64 `json:"rows"`
	// Attachments・SharedDocuments・MailAttachments は、比べたファイルの数（入れ替えた場所だけ）
	Attachments     int `json:"attachments"`
	SharedDocuments int `json:"shared_documents"`
	MailAttachments int `json:"mail_attachments"`
	// Replaced は、入れ替えた場所（database・attachments・shared-documents・mail-attachments）
	Replaced []string `json:"replaced"`
}

// comparisonOf は、置いて確かめ終えたあとに、比べたものの数をまとめる（verifyPlaced に通ったときだけ呼ぶ）。
func comparisonOf(info PendingRestoreInfo, dirs RestoreDirs) *RestoreComparison {
	c := &RestoreComparison{Tables: len(info.Counts), Replaced: []string{"database"}}
	for _, n := range info.Counts {
		c.Rows += n
	}
	if info.ReplaceAttachments && dirs.Attachments != "" {
		c.Attachments = countFiles(dirs.Attachments)
		c.Replaced = append(c.Replaced, "attachments")
	}
	if info.ReplaceShared && dirs.SharedDocuments != "" {
		c.SharedDocuments = countFiles(dirs.SharedDocuments)
		c.Replaced = append(c.Replaced, "shared-documents")
	}
	if info.ReplaceMail && dirs.MailAttachments != "" {
		c.MailAttachments = countFiles(dirs.MailAttachments)
		c.Replaced = append(c.Replaced, "mail-attachments")
	}
	return c
}
