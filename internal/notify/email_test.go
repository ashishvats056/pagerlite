package notify

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEmailFactoryErrors(t *testing.T) {
	tests := []struct{ settings, want string }{
		{"from: a@example.com", "host is required"},
		{"host: smtp.example.com", "from is required"},
		{"host: smtp.example.com:587\nfrom: a@example.com", "host must be a host name"},
		{"host: smtp.example.com\nfrom: not-an-address", "from is not a valid email address"},
		{"host: smtp.example.com\nfrom: a@example.com\nstarttls: false\nport: 25", "requires port 465"},
		{"host: smtp.example.com\nfrom: a@example.com\nport: 70000", "port must be 1-65535"},
		{"host: smtp.example.com\nfrom: a@example.com\nusername: u", "username and password must be set together"},
		{"host: smtp.example.com\nfrom: a@example.com\ntls: true", "unknown key \"tls\""},
	}
	for _, tc := range tests {
		wantBuildErr(t, "email", tc.settings, tc.want)
	}
	n := mustBuild(t, "email", "host: smtp.example.com\nfrom: a@example.com\nstarttls: false").(*email)
	if n.s.Port != 465 || n.starttls {
		t.Errorf("implicit TLS defaults: port %d starttls %v", n.s.Port, n.starttls)
	}
	n = mustBuild(t, "email", "host: smtp.example.com\nfrom: a@example.com").(*email)
	if n.s.Port != 587 || !n.starttls {
		t.Errorf("defaults: port %d starttls %v", n.s.Port, n.starttls)
	}
}

func TestBuildEmailHeaders(t *testing.T) {
	from, _ := mail.ParseAddress("Pager <pager@example.com>")
	to, _ := mail.ParseAddress("alice@example.com")
	data := string(buildEmail(from, to, "[CRITICAL] DB\r\nBcc: evil@example.com ünïcode", "line1\nline2 "+strings.Repeat("x", 200),
		time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)))
	head, body, _ := strings.Cut(data, "\r\n\r\n")
	if strings.Contains(head, "\r\nBcc:") {
		t.Errorf("header injection: %q", head)
	}
	for _, want := range []string{"From: \"Pager\" <pager@example.com>\r\n", "To: <alice@example.com>\r\n",
		"Subject: =?utf-8?q?", "Date: Fri, 02 Jan 2026 03:04:05 +0000", "Content-Transfer-Encoding: quoted-printable"} {
		if !strings.Contains(head, want) {
			t.Errorf("header lacks %q:\n%s", want, head)
		}
	}
	if !strings.HasPrefix(body, "line1\r\nline2 ") {
		t.Errorf("body = %q", body)
	}
	for _, line := range strings.Split(body, "\r\n") {
		if len(line) > 76 {
			t.Errorf("body line too long (%d)", len(line))
		}
	}
	if headerValue("a\r\nb") != "a  b" {
		t.Error("headerValue kept CR/LF")
	}
}

// smtpSession records what the fake SMTP server saw.
type smtpSession struct {
	mu       sync.Mutex
	auth     string
	mailFrom string
	rcpt     string
	data     string
	tls      bool
}

// fakeSMTP serves one SMTP session per connection on 127.0.0.1.
func fakeSMTP(t *testing.T, cert tls.Certificate, offerStartTLS, implicitTLS bool) (string, *smtpSession) {
	t.Helper()
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}}
	var ln net.Listener
	var err error
	if implicitTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", cfg)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &smtpSession{tls: implicitTLS}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c, cfg, offerStartTLS)
		}
	}()
	return ln.Addr().String(), s
}

func (s *smtpSession) serve(c net.Conn, cfg *tls.Config, offerStartTLS bool) {
	defer c.Close()
	rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
	say := func(l string) { rw.WriteString(l + "\r\n"); rw.Flush() }
	say("220 fake ESMTP")
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		s.mu.Lock()
		secure := s.tls
		s.mu.Unlock()
		switch {
		case cmd == "EHLO":
			if offerStartTLS && !secure {
				say("250-fake\r\n250-STARTTLS\r\n250 AUTH PLAIN")
			} else {
				say("250-fake\r\n250 AUTH PLAIN")
			}
		case cmd == "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, cfg)
			if tc.Handshake() != nil {
				return
			}
			c = tc
			rw = bufio.NewReadWriter(bufio.NewReader(tc), bufio.NewWriter(tc))
			s.mu.Lock()
			s.tls = true
			s.mu.Unlock()
		case cmd == "AUTH":
			s.set(func() { s.auth = line })
			say("235 ok")
		case cmd == "MAIL":
			s.set(func() { s.mailFrom = line })
			say("250 ok")
		case cmd == "RCPT":
			s.set(func() { s.rcpt = line })
			say("250 ok")
		case cmd == "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := rw.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			s.set(func() { s.data = b.String() })
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("500 what")
		}
	}
}

func (s *smtpSession) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// testCert borrows httptest's certificate (valid for 127.0.0.1).
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	return srv.TLS.Certificates[0], srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
}

func testEmail(t *testing.T, addr, extra string, pool *x509.CertPool) *email {
	t.Helper()
	_, port, _ := net.SplitHostPort(addr)
	n := mustBuild(t, "email", "host: 127.0.0.1\nport: "+port+"\nfrom: Pager <pager@example.com>\n"+extra).(*email)
	n.tls.RootCAs = pool
	return n
}

func TestEmailSendSTARTTLS(t *testing.T) {
	cert, pool := testCert(t)
	addr, sess := fakeSMTP(t, cert, true, false)
	n := testEmail(t, addr, "username: bot\npassword: smtp-secret", pool)
	if err := n.Send(context.Background(), Recipient{Address: "alice@example.com"}, message(1, KindAlert)); err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	wantAuth := "AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00bot\x00smtp-secret"))
	if !sess.tls || sess.auth != wantAuth || sess.mailFrom != "MAIL FROM:<pager@example.com>" ||
		sess.rcpt != "RCPT TO:<alice@example.com>" {
		t.Errorf("session tls=%v auth=%q mail=%q rcpt=%q", sess.tls, sess.auth, sess.mailFrom, sess.rcpt)
	}
	if !strings.Contains(sess.data, "Subject: [CRITICAL] DB down\r\n") || !strings.Contains(sess.data, "Ack/resolve: ") {
		t.Errorf("data = %q", sess.data)
	}
}

func TestEmailSendImplicitTLS(t *testing.T) {
	cert, pool := testCert(t)
	addr, sess := fakeSMTP(t, cert, false, true)
	n := mustBuild(t, "email", "host: 127.0.0.1\nfrom: pager@example.com\nstarttls: false").(*email)
	n.tls.RootCAs = pool
	_, port, _ := net.SplitHostPort(addr)
	n.s.Port, _ = strconv.Atoi(port) // 465 passes validation; dial the fake's real port
	if err := n.Send(context.Background(), Recipient{Address: "alice@example.com"}, message(1, KindAlert)); err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.auth != "" || sess.rcpt != "RCPT TO:<alice@example.com>" {
		t.Errorf("session auth=%q rcpt=%q", sess.auth, sess.rcpt)
	}
}

func TestEmailSendFailures(t *testing.T) {
	cert, pool := testCert(t)
	addr, _ := fakeSMTP(t, cert, false, false)
	n := testEmail(t, addr, "", pool)
	err := n.Send(context.Background(), Recipient{Address: "alice@example.com"}, message(1, KindAlert))
	if err == nil || !strings.Contains(err.Error(), "does not offer STARTTLS") {
		t.Errorf("no STARTTLS: %v", err)
	}
	if err := n.Send(context.Background(), Recipient{}, message(1, KindAlert)); !errors.Is(err, errNoAddress) {
		t.Errorf("no address: %v", err)
	}
	if err := n.Send(context.Background(), Recipient{Address: "bad\r\naddr"}, message(1, KindAlert)); err == nil {
		t.Error("invalid recipient accepted")
	}
	if err := n.Send(canceledCtx(), Recipient{Address: "alice@example.com"}, message(1, KindAlert)); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	// A server that greets and then never answers: ctx deadline must end it.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			c.Write([]byte("220 slow\r\n"))
			time.Sleep(3 * time.Second)
			c.Close()
		}
	}()
	slow := testEmail(t, ln.Addr().String(), "", pool)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = slow.Send(ctx, Recipient{Address: "alice@example.com"}, message(1, KindAlert))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Errorf("slow server: %v after %v", err, time.Since(start))
	}
}
