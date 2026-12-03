package folderpick

import (
	"context"
	"errors"
	"testing"
)

// この起動で窓を出せるかは、出せないなら理由と一緒に返す（画面は、その理由と「詳しい設定」を案内する）。
func TestAvailableGivesReason(t *testing.T) {
	ok, why := Available()
	if !ok && why == "" {
		t.Fatal("窓を出せないのに、理由がありません")
	}
	if ok && why != "" {
		t.Fatalf("出せるのに理由があります: %s", why)
	}
}

// 本物の窓を出す口がある（試験では差し替える。本物は、人がデスクトップで確かめる: picker_manual_test.go）。
func TestNativeIsSet(t *testing.T) {
	if Native() == nil {
		t.Fatal("本物の窓を出す口がありません")
	}
}

// 期限がもう来ている要求では、窓を出したとしても、すぐに閉じて「キャンセル」として返す（画面に窓を残さない）。
// 窓を出せない起動（サービスなど）では、出せないことを返す。
func TestNativeReturnsWithoutUserWhenContextDone(t *testing.T) {
	if ok, _ := Available(); ok {
		t.Skip("この PC では窓を出せるため、本物の窓を出す確かめは picker_manual_test.go で行う（人のデスクトップに窓を出さない）")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Native()(ctx, Options{Title: "試験"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("窓を出せない起動なのに: %v", err)
	}
}
