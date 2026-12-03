package lantls

import (
	"bufio"
	"errors"
	"net"
	"sync"
	"time"
)

// tlsHandshakeRecord は、TLS の握手の記録の最初の 1 バイト（ContentType handshake）。
const tlsHandshakeRecord = 0x16

// peekTimeout は、つないだあと最初の 1 バイトを待つ長さ（届かなければ切る）。
const peekTimeout = 15 * time.Second

// Split は、1 つの待ち受け（同じポート）に届いた接続を、TLS（最初の 1 バイトが TLS の握手）と、それ以外（平文の HTTP）に分ける。
// 親機の画面（http://localhost）はそのまま使え、子機（社内 LAN）からは同じポートで https:// を開ける。
// どちらかの Close で、もとの待ち受けを閉じる。
func Split(l net.Listener) (tlsL, plainL net.Listener) {
	s := &splitter{base: l, tlsCh: make(chan net.Conn), plainCh: make(chan net.Conn), done: make(chan struct{})}
	go s.run()
	return &chanListener{s: s, ch: s.tlsCh}, &chanListener{s: s, ch: s.plainCh}
}

type splitter struct {
	base           net.Listener
	tlsCh, plainCh chan net.Conn
	done           chan struct{}
	once           sync.Once
	closeErr       error
}

func (s *splitter) run() {
	for {
		c, err := s.base.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			_ = s.close()
			return
		}
		go s.route(c)
	}
}

// route は、最初の 1 バイトを見て、TLS か平文かに振り分ける（読んだ 1 バイトは、振り分けた先でもう一度読める）。
func (s *splitter) route(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(peekTimeout))
	br := bufio.NewReader(c)
	b, err := br.Peek(1)
	_ = c.SetReadDeadline(time.Time{})
	if err != nil {
		_ = c.Close()
		return
	}
	ch := s.plainCh
	if b[0] == tlsHandshakeRecord {
		ch = s.tlsCh
	}
	select {
	case ch <- &peekedConn{Conn: c, r: br}:
	case <-s.done:
		_ = c.Close()
	}
}

func (s *splitter) close() error {
	s.once.Do(func() {
		close(s.done)
		s.closeErr = s.base.Close()
	})
	return s.closeErr
}

type chanListener struct {
	s  *splitter
	ch chan net.Conn
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.s.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error   { return l.s.close() }
func (l *chanListener) Addr() net.Addr { return l.s.base.Addr() }

// peekedConn は、振り分けのために先に読んだ分を、もう一度読めるようにした接続。
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
