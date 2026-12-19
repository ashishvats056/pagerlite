package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"pagerlite/internal/config"
)

// exec runs a local program for anything else (Asterisk, a GSM modem, an
// in-house tool). No shell is involved: command is the argv.
//
//	type: exec
//	to: phone
//	command: ["/usr/local/bin/page-modem", "--port", "/dev/ttyUSB0"]
//	timeout: 30s
//	env: {MODEM_PIN: "${MODEM_PIN}"}   # static extra variables
//
// The program gets only PATH, HOME, LANG, the env above and:
//
//	PAGER_KIND PAGER_TO PAGER_NAME PAGER_USER_ID PAGER_HEADLINE PAGER_TEXT
//	PAGER_SEVERITY PAGER_ACK_URL PAGER_COUNT PAGER_NOTE
//
// and on stdin a JSON document {kind, to, name, user_id, headline, text,
// severity, ack_url, count, note, items: [{incident_id, title, summary,
// severity, links}]}. Exit code 0 means delivered; otherwise the exit code
// and the first 500 bytes of stderr are reported. On timeout the process
// is killed.
type execSettings struct {
	Command []string          `yaml:"command"`
	Timeout config.Duration   `yaml:"timeout"`
	Env     map[string]string `yaml:"env"`
}

const maxStderr = 500

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type execChannel struct {
	s execSettings
}

func init() { Register("exec", newExec) }

func newExec(_ string, ch config.Channel, _ Env) (Notifier, error) {
	var s execSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	if len(s.Command) == 0 || s.Command[0] == "" {
		return nil, errors.New("command is required (a list: program path, then arguments)")
	}
	if !filepath.IsAbs(s.Command[0]) {
		return nil, errors.New("command[0] must be an absolute path")
	}
	if st, err := os.Stat(s.Command[0]); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
		return nil, fmt.Errorf("command[0] %s is not an executable file", s.Command[0])
	}
	if s.Timeout.Duration == 0 {
		s.Timeout.Duration = MaxSendTime
	}
	if s.Timeout.Duration < 0 || s.Timeout.Duration > MaxSendTime {
		return nil, fmt.Errorf("timeout must be between 0 and %s (start longer work in the background "+
			"and exit, so pages are not held up)", MaxSendTime)
	}
	for k := range s.Env {
		if !envNameRe.MatchString(k) || strings.HasPrefix(k, "PAGER_") {
			return nil, fmt.Errorf("env: %q is not a valid variable name (PAGER_ is reserved)", k)
		}
	}
	return &execChannel{s: s}, nil
}

func (e *execChannel) Send(ctx context.Context, to Recipient, msg Message) error {
	stdin, err := payloadJSON(to, msg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, e.s.Timeout.Duration)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.s.Command[0], e.s.Command[1:]...)
	cmd.Env = e.environ(templateData(to, msg))
	cmd.Stdin = bytes.NewReader(stdin)
	stderr := &headBuffer{max: maxStderr}
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second // children holding the pipes cannot hang us
	err = cmd.Run()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("exec: killed: %w", ctx.Err())
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		detail := redactDigits(OneLine(stderr.String(), 0))
		if detail == "" {
			return fmt.Errorf("exec: exit code %d", exitErr.ExitCode())
		}
		return fmt.Errorf("exec: exit code %d: %s", exitErr.ExitCode(), detail)
	}
	return fmt.Errorf("exec: %w", err)
}

// environ is the child's whole environment: a few safe parent variables,
// the static env setting and the PAGER_* data. Nothing else is inherited.
func (e *execChannel) environ(d TemplateData) []string {
	env := []string{"PATH=" + orDefault(os.Getenv("PATH"), "/usr/local/bin:/usr/bin:/bin")}
	for _, k := range []string{"HOME", "LANG"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	keys := make([]string, 0, len(e.s.Env))
	for k := range e.s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+e.s.Env[k])
	}
	return append(env,
		"PAGER_KIND="+d.Kind,
		"PAGER_TO="+d.To,
		"PAGER_NAME="+d.Name,
		"PAGER_USER_ID="+d.UserID,
		"PAGER_HEADLINE="+d.Headline,
		"PAGER_TEXT="+d.Text,
		"PAGER_SEVERITY="+d.Severity,
		"PAGER_ACK_URL="+d.AckURL,
		"PAGER_COUNT="+strconv.Itoa(d.Count),
		"PAGER_NOTE="+d.Note,
	)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// payload is the JSON document given to exec on stdin and sent by the http
// channel when it has no body template.
type payload struct {
	Kind     string        `json:"kind"`
	To       string        `json:"to"`
	Name     string        `json:"name"`
	UserID   string        `json:"user_id"`
	Headline string        `json:"headline"`
	Text     string        `json:"text"`
	Severity string        `json:"severity"`
	AckURL   string        `json:"ack_url"`
	Count    int           `json:"count"`
	Note     string        `json:"note"`
	Items    []payloadItem `json:"items"`
}

type payloadItem struct {
	IncidentID int64    `json:"incident_id"`
	Title      string   `json:"title"`
	Summary    string   `json:"summary"`
	Severity   string   `json:"severity"`
	Links      []string `json:"links"`
}

func payloadJSON(to Recipient, msg Message) ([]byte, error) {
	d := templateData(to, msg)
	p := payload{Kind: d.Kind, To: d.To, Name: d.Name, UserID: d.UserID, Headline: d.Headline,
		Text: d.Text, Severity: d.Severity, AckURL: d.AckURL, Count: d.Count, Note: d.Note,
		Items: make([]payloadItem, 0, len(msg.Items))}
	for _, it := range msg.Items {
		links := it.Links
		if links == nil {
			links = []string{}
		}
		p.Items = append(p.Items, payloadItem{IncidentID: it.IncidentID, Title: it.Title,
			Summary: it.Summary, Severity: string(it.Severity), Links: links})
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return b, nil
}

// headBuffer keeps the first max bytes written and discards the rest
// without failing the writer.
type headBuffer struct {
	buf bytes.Buffer
	max int
}

func (h *headBuffer) Write(p []byte) (int, error) {
	if room := h.max - h.buf.Len(); room > 0 {
		h.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (h *headBuffer) String() string { return h.buf.String() }
