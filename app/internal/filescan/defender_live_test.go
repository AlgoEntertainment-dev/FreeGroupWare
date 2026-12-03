package filescan_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/filescan"
)

// 本物の Microsoft Defender を呼ぶ試験。GYOMU_TEST_DEFENDER=1 のときだけ動く（ふだんの go test では飛ばす）。
//
// 無害なファイルは「安全」、試験用の文字列 EICAR（ウイルス対策ソフトの動きを確かめるための、害の無い決まった文字列。
// 本物のマルウェアではない）は「見つかった」になることを確かめる。EICAR はソースに 1 続きで書かず、実行のときに組み立てる。
// Defender のリアルタイム保護が書き込みの時点で止めた・消したときも「見つかった」になる。この PC に通知が出ることがある。
func TestDefenderLive(t *testing.T) {
	if os.Getenv("GYOMU_TEST_DEFENDER") != "1" {
		t.Skip("本物の Microsoft Defender を呼ぶ試験は、GYOMU_TEST_DEFENDER=1 のときだけ動かします")
	}
	d := filescan.NewDefender("")
	st := d.Status(ctx)
	t.Logf("検査器の状態: ready=%v engine=%s signature=%s updated=%s detail=%s", st.Ready, st.EngineVersion, st.SignatureVersion, st.SignatureUpdated, st.Detail)
	if !st.Ready {
		t.Fatalf("Microsoft Defender を使えません: %s", st.Detail)
	}
	dir := t.TempDir()
	in := filescan.New(filescan.Options{Dir: dir, Scanner: d, Timeout: 120 * time.Second})

	start := time.Now()
	f, err := in.Receive(ctx, filescan.Request{Name: "害の無いメモ.txt", Body: strings.NewReader("打ち合わせのメモです。害はありません。\r\n"),
		MaxBytes: 1 << 20, Policy: filescan.AllKnown(), Channel: filescan.ChannelAttachment})
	if err != nil {
		t.Fatalf("無害なファイルを受け付けませんでした: %v", err)
	}
	t.Logf("無害なファイル: 安全（%v）", time.Since(start).Round(time.Millisecond))
	f.Discard()

	// 部品を順を入れ替えて置き、実行のときに正しい順に並べる（ソースにも、試験の実行ファイルにも、1 続きで入らないように）
	pieces := []string{"TEST-FILE!$H+H*", `X5O!P%@AP[4\PZX54(P^)7CC)7}$`, "ANTIVIRUS-", "EICAR-STANDARD-"}
	var eicar strings.Builder
	for _, i := range []int{1, 3, 2, 0} {
		eicar.WriteString(pieces[i])
	}
	start = time.Now()
	_, err = in.Receive(ctx, filescan.Request{Name: "eicar.txt", Body: strings.NewReader(eicar.String()),
		MaxBytes: 1 << 20, Policy: filescan.AllKnown(), Channel: filescan.ChannelAttachment})
	var se *filescan.ScanError
	if !errors.As(err, &se) || se.Verdict != filescan.VerdictInfected {
		t.Fatalf("EICAR を見つけませんでした: %v", err)
	}
	t.Logf("EICAR: %s（%v）: %s", se.Verdict, time.Since(start).Round(time.Millisecond), se.AdminMessage())
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("隔離の場所に残っています: %d 件", len(entries))
	}
}
