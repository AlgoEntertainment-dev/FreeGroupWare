package server

import "gyomu/app/internal/httpx"

// retiredApprovalTarget は、前の版の「自社の台帳」の承認の対象。DB の表（approval_target_type）には行が残るが、
// この版では使わない（承認設定の画面にも出さず、ルートを作ったり変えたりさせない）。
const retiredApprovalTarget = "custom_record"

// retiredApprovalRouteError は、使わない承認の対象のルートを作る・変える・消そうとしたときの誤り。
func retiredApprovalRouteError() error {
	return httpx.UnprocessableEntity("この承認の対象は、この版では使いません。")
}
