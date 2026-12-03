package datalocation

import (
	"path/filepath"
	"strings"
)

// Candidate は、業務データの保存場所の候補（はじめての起動の画面に出す）。
type Candidate struct {
	Path       string `json:"path"`
	Drive      string `json:"drive"`
	FileSystem string `json:"file_system,omitempty"`
	FreeBytes  uint64 `json:"free_bytes"`
	// Default は、既定の場所（%ProgramData% の下）であること
	Default bool `json:"default"`
}

// Candidates は、既定の場所と、ほかの内蔵ドライブ（取り外せない・NTFS か ReFS・空きが 1 GiB 以上）の「<ドライブ>\<suffix>」を候補にする。
// volumes は "D:" の形のドライブの一覧（Volumes）。候補は案内だけで、決める前に Check で確かめる。
func Candidates(sys System, volumes []string, defaultRoot, suffix string) []Candidate {
	if sys == nil {
		sys = DefaultSystem()
	}
	out := []Candidate{}
	defVol := strings.ToUpper(filepath.VolumeName(defaultRoot))
	if defaultRoot != "" {
		c := Candidate{Path: defaultRoot, Drive: defVol, Default: true}
		if defVol != "" {
			if fs, err := sys.FileSystem(defVol + `\`); err == nil {
				c.FileSystem = fs
			}
			if free, err := sys.FreeBytes(defVol + `\`); err == nil {
				c.FreeBytes = free
			}
		}
		out = append(out, c)
	}
	if suffix == "" {
		return out
	}
	for _, v := range volumes {
		vol := strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(v), `\`))
		if len(vol) != 2 || vol[1] != ':' || vol == defVol {
			continue
		}
		root := vol + `\`
		if kind, err := sys.DriveType(root); err != nil || kind != DriveFixed {
			continue
		}
		if ext, err := sys.ExternalBus(vol); err == nil && ext {
			continue
		}
		fs, err := sys.FileSystem(root)
		if err != nil || !(strings.EqualFold(fs, "NTFS") || strings.EqualFold(fs, "ReFS")) {
			continue
		}
		free, err := sys.FreeBytes(root)
		if err != nil || free < minFree {
			continue
		}
		out = append(out, Candidate{Path: filepath.Join(root, suffix), Drive: vol, FileSystem: fs, FreeBytes: free})
	}
	return out
}
