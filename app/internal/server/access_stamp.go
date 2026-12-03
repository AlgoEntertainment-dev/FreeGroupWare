package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
)

// accessStampHeader は、利用者の権限と会社で使う機能の「印」を返す見出し。
//
// 権限の判定は要求のたびにサーバーで行う（管理者が権限を外せば、次の要求から断る）。
// 画面は、この印が手元の印と違ったら状態（/api/bootstrap）を読み直し、メニューと画面の出し分けを直す。
const accessStampHeader = "X-Gyomu-Access"

// accessStamp は、利用者の権限（範囲つき）と会社で使う機能から作る短い印。
func (s *Server) accessStamp(ctx context.Context, p *rbac.Principal) (string, error) {
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return "", err
	}
	perms := p.Permissions()
	keys := make([]string, 0, len(perms)+len(enabled))
	for k, v := range perms {
		keys = append(keys, "p:"+k+"="+string(v))
	}
	for id, on := range enabled {
		if on {
			keys = append(keys, "m:"+id)
		}
	}
	sort.Strings(keys)
	sum := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(sum[:8]), nil
}
