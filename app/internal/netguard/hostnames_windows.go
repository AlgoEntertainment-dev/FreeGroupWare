//go:build windows

package netguard

import (
	"os"

	"golang.org/x/sys/windows"
)

// systemHostnames は、親機の名前を読む（コンピューター名と、DNS の末尾が設定されていれば、それを付けた名前）。
//
// 例: OFFICE-PC と office-pc.example.local。登録しなくても、この名前で開ける。
func systemHostnames() []string {
	var out []string
	if h, err := os.Hostname(); err == nil && h != "" {
		out = append(out, h)
	}
	for _, t := range []uint32{
		windows.ComputerNameNetBIOS,
		windows.ComputerNameDnsFullyQualified,
		windows.ComputerNamePhysicalDnsFullyQualified,
	} {
		if n := computerName(t); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func computerName(nameType uint32) string {
	n := uint32(256)
	buf := make([]uint16, n)
	if err := windows.GetComputerNameEx(nameType, &buf[0], &n); err != nil || n == 0 || int(n) > len(buf) {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}
