package backup

// 別の媒体へ写す。
//
// 常につないだままの外付けの媒体は、親機と一緒にランサムウェアに暗号化されるおそれがある。
// 2 台の媒体を交互に使い、写し終えたら取り外して保管する（親機から常に書き込める場所に置かない世代を作る）ため、
// 保存したバックアップを別の媒体へ写す（途中の名前で書き、読み戻して SHA-256 を照合してから置く）。写した媒体は記録して、画面に出す。

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// CopyResult は、別の媒体へ写した結果。
type CopyResult struct {
	Name      string     `json:"name"`
	Dir       string     `json:"dir"`
	SHA256    string     `json:"sha256"`
	SizeBytes int64      `json:"size_bytes"`
	Volume    VolumeInfo `json:"volume"`
	// SameDisk は、写した先が業務データと同じ物理ディスクにあること
	SameDisk bool   `json:"same_disk"`
	Warning  string `json:"warning,omitempty"`
	Message  string `json:"message"`
	// Format は写したものの形式（store: 世代・archive: 前の形式の書庫）
	Format string `json:"format,omitempty"`
	// CopiedBlobs・SkippedBlobs・CopiedBytes は、世代を写したときの、新しく写した塊・写す先にあった塊の数と、写した大きさ
	CopiedBlobs  int   `json:"copied_blobs,omitempty"`
	SkippedBlobs int   `json:"skipped_blobs,omitempty"`
	CopiedBytes  int64 `json:"copied_bytes,omitempty"`
	// Warnings は、写す先の古い世代を片付けたときの注意
	Warnings []string `json:"warnings,omitempty"`
}

// CopyTo は、保存したバックアップを別の媒体（外付けの SSD・HDD・USB メモリなど）のフォルダへ写す。
func (m *Manager) CopyTo(ctx context.Context, name, destDir string) (*CopyResult, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	defer m.track(ActivityCopy, "別の媒体へ写しています")()
	src, err := m.resolve(name)
	if err != nil {
		return nil, err
	}
	destDir = strings.TrimSpace(destDir)
	if !filepath.IsAbs(destDir) {
		return nil, &Error{Kind: KindInvalid, Message: "写す先は、ドライブ名から始まる場所で指定してください（例: E:\\バックアップ）。"}
	}
	destDir = filepath.Clean(destDir)
	if samePath(destDir, m.BackupDir()) {
		return nil, &Error{Kind: KindInvalid, Message: "いまの保存先と同じ場所です。別の媒体のフォルダを指定してください。"}
	}
	if reason := m.forbiddenBackupDir(destDir); reason != "" {
		return nil, &Error{Kind: KindInvalid, Message: reason}
	}
	if h := probeDir(destDir); !h.OK {
		return nil, &Error{Kind: h.Kind, Message: h.Problem, Remedy: h.Remedy}
	}
	if isGenName(name) {
		// 世代は、写す先の世代の置き場へ、足りない塊だけを写す
		return m.copyGenTo(ctx, name, destDir)
	}
	sum, size, err := hashFile(src)
	if err != nil {
		return nil, readFailure(err)
	}
	// この PC で作ったときの記録と違うもの（書き換えられたもの）は写さない
	recs := m.recordsByName(ctx)[name]
	match, here := false, false
	for _, r := range recs {
		match = match || r.SHA256 == sum
		here = here || r.Origin == "here"
	}
	if here && !match {
		return nil, &Error{Kind: KindBroken, Message: "このバックアップは、作ったときの記録（SHA-256）と違います。書き換えられた可能性があるため、写しません。"}
	}
	if free, err := m.freeBytes(destDir); err == nil && free < uint64(size+destReserve) {
		return nil, &Error{Kind: KindNoSpace,
			Message: fmt.Sprintf("写す先の空き容量が足りません（バックアップ %s・空き %s）。写す先には何も書いていません。", humanBytes(uint64(size)), humanBytes(free)),
			Remedy:  "空きの多い媒体を使うか、媒体の中の古いバックアップを整理してください。"}
	}
	base, suffix := splitArchiveName(name)
	placed, _, err := placeFile(src, destDir, base, suffix, sum)
	if err != nil {
		return nil, err
	}
	vol := m.volume(destDir)
	same, how := samePhysicalDisk(m.volume(m.dbPath), vol)
	m.saveMedium(ctx, placed, sum, "copied", destDir, vol, same)
	res := &CopyResult{Name: placed, Dir: destDir, SHA256: sum, SizeBytes: size, Volume: vol, SameDisk: same, Format: FormatArchive}
	res.Message = fmt.Sprintf("「%s」へ写して、読み戻して照合しました（%s）。", destDir, placed)
	if same {
		res.Warning = sameDiskWarning(how)
	} else {
		res.Message += "写し終えたら、媒体を取り外して、親機から離れた場所に保管してください。"
	}
	return res, nil
}

// splitArchiveName は、書庫の名前を、頭と末尾（.zip・.zip.enc）に分ける。
func splitArchiveName(name string) (string, string) {
	for _, s := range []string{".zip.enc", ".zip"} {
		if strings.HasSuffix(name, s) {
			return strings.TrimSuffix(name, s), s
		}
	}
	return name, ""
}
