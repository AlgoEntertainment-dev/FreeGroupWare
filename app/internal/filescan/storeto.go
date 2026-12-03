package filescan

import (
	"context"
	"errors"
	"fmt"

	"gyomu/app/internal/filestore"
)

// StoreTo は、検査を通ったファイルを、置き場 st の鍵 key に置く。隔離の場所から移す
// （MoveTo と同じ。移すときにウイルス対策ソフトが止めたら「見つかった」として記録する）。
// 置けなかったときも、隔離の場所には何も残さない。
func (f *File) StoreTo(ctx context.Context, st filestore.Store, key, contentType string) error {
	if f.done {
		return errors.New("受け取ったファイルは、すでに移したか消しました")
	}
	ps, ok := st.(filestore.PathStore)
	if !ok {
		f.Discard()
		return fmt.Errorf("この置き場（%s）には、受け取ったファイルを置けません", st.Kind())
	}
	dst, err := ps.Path(key)
	if err != nil {
		f.Discard()
		return err
	}
	return f.MoveTo(ctx, dst)
}
