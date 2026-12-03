package server

import (
	"net"
	"net/http"
	"strings"
)

// requestFromThisPC は、この端末（親機）のブラウザからの要求か（接続元と名前の両方で確かめる。storage_setup.go の localOnly と同じ決まり）。
func requestFromThisPC(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() {
		return false
	}
	name := r.Host
	if h, _, err := net.SplitHostPort(name); err == nil {
		name = h
	}
	name = strings.Trim(name, "[]")
	return strings.EqualFold(name, "localhost") || name == "127.0.0.1" || name == "::1"
}

// publicVersion は、ログインの前に見せてよい版（「+」のあとのコミットの印を外す）。
func publicVersion(v string) string {
	if i := strings.IndexByte(v, '+'); i >= 0 {
		return v[:i]
	}
	return v
}
