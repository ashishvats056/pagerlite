package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"pagerlite/internal/config"
)

// email sends a plain-text mail over SMTP. Credentials are only ever sent
// over TLS: STARTTLS (default, port 587) is required when starttls is true;
// with starttls: false the port must be 465 (implicit TLS).
//
//	type: email
//	to: email
//	host: smtp.example.com
//	port: 587
//	username: ${SMTP_USER}     # optional; no AUTH when empty
//	password: ${SMTP_PASSWORD}
//	from: "Pager <pager@example.com>"
//	starttls: true
type emailSettings struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	From     string `yaml:"from"`
	StartTLS *bool  `yaml:"starttls"`
}

const (
	smtpDialTimeout    = 15 * time.Second
	smtpSessionTimeout = 60 * time.Second
)

// smtpDialFunc opens the connection; implicit TLS when tlsCfg is non-nil.
type smtpDialFunc func(ctx context.Context, addr string, tlsCfg *tls.Config) (net.Conn, error)

func dialSMTP(ctx context.Context, addr string, tlsCfg *tls.Config) (net.Conn, error) {
	d := &net.Dialer{Timeout: smtpDialTimeout}
	if tlsCfg != nil {
		return (&tls.Dialer{NetDialer: d, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	}
	return d.DialContext(ctx, "tcp", addr)
}

type email struct {
	s        emailSettings
	from     *mail.Address
	starttls bool
	dial     smtpDialFunc
	tls      *tls.Config // ServerName set; tests add RootCAs
}

func init() { Register("email", newEmail) }

func newEmail(_ string, ch config.Channel, _ Env) (Notifier, error) {
	var s emailSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	if err := required([2]string{"host", s.Host}, [2]string{"from", s.From}); err != nil {
		return nil, err
	}
	if strings.ContainsAny(s.Host, "/: \r\n") {
		return nil, errors.New("host must be a host name without scheme or port")
	}
	from, err := mail.ParseAddress(s.From)
	if err != nil {
		return nil, errors.New("from is not a valid email address")
	}
	starttls := s.StartTLS == nil || *s.StartTLS
	if s.StartTLS == nil && s.Port == 465 {
		starttls = false // 465 is implicit TLS; STARTTLS there would hang
	}
	if starttls && s.Port == 465 {
		return nil, errors.New("port 465 is implicit TLS; remove starttls or set it to false")
	}
	if s.Port == 0 {
		s.Port = 587
		if !starttls {
			s.Port = 465
		}
	}
	if s.Port < 1 || s.Port > 65535 {
		return nil, errors.New("port must be 1-65535")
	}
	if !starttls && s.Port != 465 {
		return nil, errors.New("starttls: false requires port 465 (implicit TLS); plain SMTP is not supported")
	}
	if (s.Username == "") != (s.Password == "") {
		return nil, errors.New("username and password must be set together")
	}
	return &email{s: s, from: from, starttls: starttls, dial: dialSMTP,
		tls: &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}}, nil
}

func (e *email) Send(ctx context.Context, to Recipient, msg Message) error {
	if to.Address == "" {
		return errNoAddress
	}
	rcpt, err := mail.ParseAddress(to.Address)
	if err != nil {
		return errors.New("email: recipient address is not a valid email address")
	}
	data := buildEmail(e.from, rcpt, msg.Headline(), msg.Text(0), time.Now())
	if err := e.deliver(ctx, rcpt.Address, data); err != nil {
		return fmt.Errorf("email: %w", err)
	}
	return nil
}

func (e *email) deliver(ctx context.Context, rcpt string, data []byte) error {
	var implicit *tls.Config
	if !e.starttls {
		implicit = e.tls
	}
	conn, err := e.dial(ctx, net.JoinHostPort(e.s.Host, strconv.Itoa(e.s.Port)), implicit)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	// The context closes the connection (above); this deadline is only a
	// backstop for contexts without one, so ctx errors are reported as such.
	_ = conn.SetDeadline(time.Now().Add(smtpSessionTimeout))
	c, err := smtp.NewClient(conn, e.s.Host)
	if err != nil {
		conn.Close()
		return ctxErr(ctx, fmt.Errorf("greeting: %w", err))
	}
	defer c.Close()
	if err := e.session(c, rcpt, data); err != nil {
		return ctxErr(ctx, err)
	}
	return nil
}

func (e *email) session(c *smtp.Client, rcpt string, data []byte) error {
	if err := c.Hello("localhost"); err != nil {
		return fmt.Errorf("EHLO: %w", err)
	}
	if e.starttls {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("server does not offer STARTTLS; refusing to send")
		}
		if err := c.StartTLS(e.tls); err != nil {
			return fmt.Errorf("starttls: %w", err)
		}
	}
	if e.s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", e.s.Username, e.s.Password, e.s.Host)); err != nil {
			return errors.New("auth failed") // server text may echo the user name
		}
	}
	if err := c.Mail(e.from.Address); err != nil {
		return fmt.Errorf("MAIL FROM: %w", err)
	}
	if err := c.Rcpt(rcpt); err != nil {
		return errors.New("RCPT TO rejected")
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	return c.Quit()
}

// ctxErr prefers the context's error (cancel/deadline) over the I/O error it caused.
func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%w (%v)", ctx.Err(), err)
	}
	return err
}

// buildEmail renders the RFC 5322 message. Header values are stripped of
// CR/LF (no header injection) and non-ASCII subjects are RFC 2047 encoded;
// the body is quoted-printable so long lines are safe.
func buildEmail(from, to *mail.Address, subject, body string, now time.Time) []byte {
	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, headerValue(v)) }
	header("From", from.String())
	header("To", to.String())
	header("Subject", mime.QEncoding.Encode("utf-8", OneLine(subject, 200)))
	header("Date", now.Format(time.RFC1123Z))
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	header("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(strings.ReplaceAll(body, "\n", "\r\n")))
	_ = qp.Close()
	return b.Bytes()
}

func headerValue(v string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(v)
}
