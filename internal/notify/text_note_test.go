package notify

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// A long fall-through note never pushes the headline out of a short text.
func TestTextCapsLongNote(t *testing.T) {
	msg := message(1, KindAlert)
	msg.Note = "level 2 could not reach anyone, sms delivery failed (" + strings.Repeat("x", 200) + ")"
	got := msg.Text(320)
	if !strings.Contains(got, "DB down") || utf8.RuneCountInString(got) > 320 {
		t.Fatalf("headline lost or text too long (%d): %q", utf8.RuneCountInString(got), got)
	}
}
