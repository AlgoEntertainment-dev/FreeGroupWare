package server_test

import (
	"path/filepath"
	"regexp"
	"strings"
)

// searchIndexNameRE は、横断検索の索引のファイルの名前（index.db・index-000001.db と、その -wal・-shm・-journal）。
// 索引は作り直しのたびに世代つきの名前になったため、決まった 1 つの名前ではなく、名前の形で見る。
var searchIndexNameRE = regexp.MustCompile(`(^|/)index(-\d+)?\.db(-wal|-shm|-journal)?$`)

// isSearchIndexName は、バックアップに入れてはいけない、横断検索の索引のファイル（か、名前に search を含むもの）かを返す。
func isSearchIndexName(name string) bool {
	return strings.Contains(name, "search") || searchIndexNameRE.MatchString(filepath.ToSlash(name))
}
