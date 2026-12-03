package lantls

import (
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

// Manager は、動いているあいだのサーバーの証明書を持つ。アドレス・名前が変わったら・期限が近づいたら作り直す
// （TLS の待ち受けは GetCertificate で、そのときの証明書を読む）。
type Manager struct {
	mu     sync.RWMutex
	ca     *CA
	cert   *tls.Certificate
	issued Issued
	set    string
	now    func() time.Time
}

// NewManager は Manager を作る（now が nil なら time.Now）。
func NewManager(ca *CA, now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{ca: ca, now: now}
}

// Update は、アドレスと名前でサーバーの証明書を作る（同じ組で期限まで間があれば、作り直さない）。作り直したら true。
func (m *Manager) Update(ips []net.IP, names []string) (bool, error) {
	key := sanKey(ips, names)
	now := m.now()
	m.mu.RLock()
	same := m.cert != nil && m.set == key && now.Add(renewBefore).Before(m.issued.NotAfter)
	ca := m.ca
	m.mu.RUnlock()
	if same {
		return false, nil
	}
	if ca == nil {
		return false, errors.New("認証局がありません")
	}
	cert, in, err := ca.IssueServer(ips, names, now)
	if err != nil {
		return false, err
	}
	m.mu.Lock()
	m.cert, m.issued, m.set = cert, in, key
	m.mu.Unlock()
	return true, nil
}

// SetCA は、作り直した認証局に替える（次の Update でサーバーの証明書も作り直す）。
func (m *Manager) SetCA(ca *CA) {
	m.mu.Lock()
	m.ca, m.set = ca, ""
	m.mu.Unlock()
}

// CA は、いまの認証局を返す。
func (m *Manager) CA() *CA {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ca
}

// Issued は、いまのサーバーの証明書の中身を返す。
func (m *Manager) Issued() Issued {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.issued
}

// TLSConfig は、TLS の待ち受けの設定（TLS 1.2 以上。証明書は、そのときのものを読む）。
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			m.mu.RLock()
			defer m.mu.RUnlock()
			if m.cert == nil {
				return nil, errors.New("サーバーの証明書がまだありません")
			}
			return m.cert, nil
		},
	}
}

// sanKey は、アドレスと名前の組の印（並びに関わらず同じ組なら同じ）。
func sanKey(ips []net.IP, names []string) string {
	var parts []string
	for _, ip := range ips {
		if ip != nil {
			parts = append(parts, "ip:"+ip.String())
		}
	}
	for _, n := range names {
		if n = normalizeName(n); n != "" {
			parts = append(parts, "dns:"+n)
		}
	}
	slices.Sort(parts)
	return strings.Join(slices.Compact(parts), ",")
}
