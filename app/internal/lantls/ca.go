// Package lantls は、社内 LAN の HTTPS に使う、親機の中だけの認証局と、親機のサーバーの証明書を扱う。
//
//   - 認証局（ルート）は ECDSA P-256・自己署名・10 年。中間の認証局を作らせない（パスの長さ 0）。使い道はサーバーの認証だけ。
//     名前の制約で、証明書を出せる先を、プライベートのアドレス（社内 LAN・VPN）と、作ったときの親機の名前・使ってよい名前・
//     社内向けの名前の末尾（.local・.lan・.internal・.home.arpa）だけに絞る。この鍵が漏れても、外のサイト（銀行など）の
//     証明書は作れない（子機のブラウザが、制約の外の証明書を受け付けない）
//   - 秘密鍵は DPAPI（secretbox。この PC の範囲）で封をして置く。平文ではどこにも書かない。バックアップ・全データの書き出しには入れない
//     （別の PC では開けない。復元した PC では作り直し、子機に入れ直してもらう）
//   - サーバーの証明書は、起動のたび・アドレスや名前が変わったときに、メモリの中で鍵を作って署名する（鍵はファイルに書かない）。
//     有効期限は 365 日（ブラウザの上限 398 日より短い）
//   - 独自の暗号は作らない（Go の標準の crypto/tls・crypto/x509 だけを使う）
package lantls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"slices"
	"strings"
	"time"
)

const (
	// CAValidity は認証局の有効期限。ServerValidity はサーバーの証明書の有効期限（ブラウザの上限 398 日より短く）。
	CAValidity     = 10 * 365 * 24 * time.Hour
	ServerValidity = 365 * 24 * time.Hour
	// renewBefore は、サーバーの証明書を作り直す、期限の手前の長さ。
	renewBefore = 30 * 24 * time.Hour
	// maxDNSName は、証明書に入れる名前の長さの上限。
	maxDNSName = 253
)

// InternalSuffixes は、名前の制約で許す、社内向けの名前の末尾（外で登録できない名前）。
var InternalSuffixes = []string{"local", "lan", "internal", "home.arpa"}

// permittedCIDRs は、名前の制約で許すアドレスの範囲（プライベート・CGNAT〈Tailscale などの VPN〉・ループバック・IPv6 のユニークローカル）。
var permittedCIDRs = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "127.0.0.0/8", "fc00::/7", "::1/128"}

// PermittedIPRanges は、名前の制約で許すアドレスの範囲を返す。
func PermittedIPRanges() []*net.IPNet {
	out := make([]*net.IPNet, 0, len(permittedCIDRs))
	for _, c := range permittedCIDRs {
		_, n, err := net.ParseCIDR(c)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}

// CA は、親機の中だけの認証局（ルート）。
type CA struct {
	Cert *x509.Certificate
	// DER は公開の証明書（子機に配る .cer の中身）。秘密鍵は入らない
	DER []byte
	key *ecdsa.PrivateKey
}

// NewCA は、認証局を作る。displayName は製品の表示名（会社名・人名は入れない）。names は、作ったときの親機の名前・使ってよい名前
// （名前の制約で許す。あとから足した名前をサーバーの証明書に入れるには、認証局を作り直す）。
func NewCA(displayName string, names []string, now time.Time) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	id := hex.EncodeToString(serial.Bytes())
	if len(id) > 8 {
		id = id[:8]
	}
	cn := strings.TrimSpace(strings.TrimSpace(displayName) + " 親機の認証局 " + strings.ToUpper(id))
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(CAValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		// 使い道はサーバーの認証だけ（コードの署名・利用者の認証などには使わせない）
		ExtKeyUsage:                 []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         permittedDNS(names),
		PermittedIPRanges:           PermittedIPRanges(),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("認証局の証明書を作れません: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{Cert: cert, DER: der, key: key}, nil
}

// Fingerprint は、認証局の証明書の SHA-256 の指紋（子機で入れる前に見比べる。例 AB:CD:…）。
func (ca *CA) Fingerprint() string {
	sum := sha256.Sum256(ca.DER)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}

// Issued は、作ったサーバーの証明書の中身（画面に出す）。
type Issued struct {
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	DNSNames  []string  `json:"dns_names"`
	IPs       []string  `json:"ips"`
	// Excluded は、証明書に入れなかった名前・アドレス（認証局の名前の制約の外・証明書に使えない文字。認証局を作り直すと入れられるものもある）
	Excluded []string `json:"excluded,omitempty"`
}

// IssueServer は、サーバーの証明書を作る（鍵はメモリの中だけ）。名前の制約の外のものは入れずに Excluded に返す。
// localhost と 127.0.0.1 は必ず入れる。
func (ca *CA) IssueServer(ips []net.IP, names []string, now time.Time) (*tls.Certificate, Issued, error) {
	var in Issued
	var okIPs []net.IP
	seenIP := map[string]bool{}
	for _, ip := range append([]net.IP{net.IPv4(127, 0, 0, 1)}, ips...) {
		if ip == nil || seenIP[ip.String()] {
			continue
		}
		seenIP[ip.String()] = true
		if ca.permitsIP(ip) {
			okIPs = append(okIPs, ip)
			in.IPs = append(in.IPs, ip.String())
		} else {
			in.Excluded = append(in.Excluded, ip.String())
		}
	}
	var okNames []string
	for _, raw := range append([]string{"localhost"}, names...) {
		n := normalizeName(raw)
		switch {
		case n == "" || net.ParseIP(n) != nil || slices.Contains(okNames, n):
		case !validDNSName(n) || !ca.permitsDNS(n):
			if !slices.Contains(in.Excluded, raw) {
				in.Excluded = append(in.Excluded, raw)
			}
		default:
			okNames = append(okNames, n)
		}
	}
	in.DNSNames = okNames
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, in, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, in, err
	}
	notAfter := now.Add(ServerValidity)
	if notAfter.After(ca.Cert.NotAfter) {
		notAfter = ca.Cert.NotAfter
	}
	cn := "localhost"
	if len(okNames) > 1 {
		cn = okNames[1]
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     okNames,
		IPAddresses:  okIPs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, in, fmt.Errorf("サーバーの証明書を作れません: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, in, err
	}
	in.NotBefore, in.NotAfter = leaf.NotBefore, leaf.NotAfter
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, in, nil
}

// permitsDNS は、名前の制約でその名前の証明書を出せるかを返す。
func (ca *CA) permitsDNS(name string) bool {
	for _, d := range ca.Cert.PermittedDNSDomains {
		if name == d || strings.HasSuffix(name, "."+d) {
			return true
		}
	}
	return false
}

// permitsIP は、名前の制約でそのアドレスの証明書を出せるかを返す。
func (ca *CA) permitsIP(ip net.IP) bool {
	for _, n := range ca.Cert.PermittedIPRanges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// permittedDNS は、名前の制約で許す名前（親機の名前・使ってよい名前・localhost・社内向けの末尾）。
func permittedDNS(names []string) []string {
	out := append([]string{"localhost"}, InternalSuffixes...)
	for _, raw := range names {
		n := normalizeName(raw)
		if n == "" || net.ParseIP(n) != nil || !validDNSName(n) || slices.Contains(out, n) {
			continue
		}
		out = append(out, n)
	}
	return out
}

func normalizeName(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// validDNSName は、証明書の名前（英数字とハイフンのラベルを点でつないだもの）として使えるかを返す（日本語の名前・空白・* は使えない）。
func validDNSName(n string) bool {
	if n == "" || len(n) > maxDNSName {
		return false
	}
	for _, label := range strings.Split(n, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func randomSerial() (*big.Int, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	if serial.Sign() == 0 {
		return nil, errors.New("通し番号を作れません")
	}
	return serial, nil
}
