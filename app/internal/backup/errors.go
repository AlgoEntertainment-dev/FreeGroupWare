package backup

import "errors"

// 失敗の種類（画面・お知らせで、原因と直し方を分けて示すため）。
const (
	KindNoSpace      = "no_space"      // 空き容量が足りない
	KindDenied       = "denied"        // 書き込みの権限が無い・書き込み禁止の媒体
	KindMissing      = "missing"       // 保存先が見つからない（媒体が外れた・ドライブが無い）
	KindMedia        = "media"         // 書き込みの途中で失敗した（媒体を抜いた・媒体の故障）
	KindReadBack     = "read_back"     // 書いたファイルを読み戻すと、内容が違った
	KindNoPassphrase = "no_passphrase" // 暗号化すると決めているのに、パスフレーズが使えない
	KindPassphrase   = "passphrase"    // 暗号化したバックアップのパスフレーズが要る・違う
	KindUnverified   = "unverified"    // 真正性を確かめられない（利用者が確かめたうえでなら進められる）
	KindBroken       = "broken"        // 壊れている・書き換えられている・記録に無いファイルが入っている
	KindTooNew       = "too_new"       // 新しい版のアプリで作った
	KindInvalid      = "invalid"       // 名前・場所の誤り
	KindBusy         = "busy"          // ほかのバックアップの作業が、同じ保存先で動いている
	KindOther        = "other"
)

// Error は、原因（Message）と直し方（Remedy）を示せるバックアップの失敗。
type Error struct {
	Kind    string
	Message string
	Remedy  string
	Err     error
	// Place は、失敗した場所（PlaceData は業務データの場所。空は保存先・バックアップのファイル）
	Place string
}

// PlaceData は、業務データの場所（作業領域・復元の作業領域・展開）での失敗の印（保存先を変えても直らない）。
const PlaceData = "data"

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + "（" + e.Err.Error() + "）"
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// AsError は err から *Error を取り出す（無ければ nil）。
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return nil
}

// writeFailure は、保存先への書き込み・フォルダの作成・読み戻しの失敗を、原因と直し方にする。
// what は「保存先に書き込む」のような、していたこと。
func writeFailure(what string, err error) *Error {
	switch ioErrorKind(err) {
	case KindNoSpace:
		return &Error{Kind: KindNoSpace, Err: err,
			Message: what + "ための空き容量が足りません。",
			Remedy:  "保存先の空き容量を増やすか、空きの多い媒体を保存先にしてください。"}
	case KindDenied:
		return &Error{Kind: KindDenied, Err: err,
			Message: what + "権限がありません（書き込み禁止の媒体か、フォルダの権限が足りません）。",
			Remedy:  "媒体の書き込み禁止のスイッチと、フォルダの権限を確かめてください。直せないときは、別の保存先を選んでください。"}
	case KindMissing:
		return &Error{Kind: KindMissing, Err: err,
			Message: "保存先が見つかりません（外付けの媒体が外れているか、ドライブの文字が変わった可能性があります）。",
			Remedy:  "媒体をつなぎ直してから、もう一度お試しください。つなぎ直したら、保存先が同じ場所（ドライブの文字）かも確かめてください。"}
	case KindMedia:
		return &Error{Kind: KindMedia, Err: err,
			Message: what + "途中で失敗しました（媒体を抜いた・媒体の故障の可能性があります）。途中まで書いたファイルは片付けました。",
			Remedy:  "媒体をつなぎ直してから、もう一度お試しください。何度も失敗するときは、別の媒体を使ってください。"}
	}
	return &Error{Kind: KindOther, Err: err,
		Message: what + "ことができませんでした。",
		Remedy:  "保存先の場所・書き込み権限・空き容量を確かめてください。"}
}

// dataWriteFailure は、業務データの場所（作業領域・復元の作業領域・展開）での書き込み・フォルダの作成の失敗を、原因と直し方にする
// （保存先の失敗と分ける。媒体をつなぎ直す・保存先を変えるでは直らないため）。what は「作業領域を作る」のような、していたこと。
func dataWriteFailure(what string, err error) *Error {
	e := &Error{Kind: KindOther, Err: err, Place: PlaceData,
		Message: what + "ことができませんでした（業務データの場所）。",
		Remedy:  "業務データのドライブの空き容量と、業務データのフォルダの権限を確かめてください。"}
	switch ioErrorKind(err) {
	case KindNoSpace:
		e.Kind, e.Message, e.Remedy = KindNoSpace, what+"ための、業務データのドライブの空き容量が足りません。",
			"業務データのドライブの空きを増やしてから、もう一度お試しください。"
	case KindDenied:
		e.Kind, e.Message, e.Remedy = KindDenied, what+"権限がありません（業務データのフォルダの権限が足りません）。",
			"業務データのフォルダを、アプリを動かす利用者が変更できるかを確かめてください。"
	case KindMissing:
		e.Kind, e.Message, e.Remedy = KindMissing, "業務データの場所が見つかりません（"+what+"とき）。",
			"業務データのドライブがつながっているかを確かめてから、もう一度お試しください。"
	case KindMedia:
		e.Kind, e.Message, e.Remedy = KindMedia, what+"途中で、業務データのドライブへの書き込みに失敗しました。",
			"ドライブに誤りが無いかを確かめてください（Windows の「エラー チェック」）。"
	}
	return e
}

// readFailure は、バックアップのファイルを読めなかったことを、原因と直し方にする。
func readFailure(err error) *Error {
	switch ioErrorKind(err) {
	case KindMissing:
		return &Error{Kind: KindMissing, Err: err,
			Message: "バックアップのファイルが見つかりません（媒体が外れているか、ファイルが消えています）。",
			Remedy:  "媒体をつなぎ直してから、一覧を読み直してください。"}
	case KindDenied:
		return &Error{Kind: KindDenied, Err: err,
			Message: "バックアップのファイルを読む権限がありません。",
			Remedy:  "フォルダの権限を確かめてください。"}
	case KindMedia:
		return &Error{Kind: KindMedia, Err: err,
			Message: "バックアップを読む途中で失敗しました（媒体を抜いた・媒体の故障の可能性があります）。",
			Remedy:  "媒体をつなぎ直してから、もう一度お試しください。"}
	}
	return &Error{Kind: KindOther, Err: err, Message: "バックアップのファイルを読めません。",
		Remedy: "媒体がつながっているか、ファイルが壊れていないかを確かめてください。"}
}
