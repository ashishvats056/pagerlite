package model

import "testing"

func TestParseSeverity(t *testing.T) {
	cases := map[string]Severity{
		"CRITICAL": SeverityCritical, " p1 ": SeverityCritical, "high": SeverityCritical,
		"warn": SeverityWarning, "sev3": SeverityWarning,
		"info": SeverityInfo, "ok": SeverityInfo,
		"": SeverityError, "weird": SeverityError, "error": SeverityError,
	}
	for in, want := range cases {
		if got := ParseSeverity(in); got != want {
			t.Errorf("%q: got %s want %s", in, got, want)
		}
	}
}

func TestEventValidate(t *testing.T) {
	ok := Event{DedupKey: "k", Action: ActionTrigger, Title: "t"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (Event{DedupKey: "k", Action: ActionResolve}).Validate(); err != nil {
		t.Fatalf("resolve needs no title: %v", err)
	}
	for i, bad := range []Event{
		{Action: ActionTrigger, Title: "t"},
		{DedupKey: "k", Action: "maybe", Title: "t"},
		{DedupKey: "k", Action: ActionTrigger},
	} {
		if bad.Validate() == nil {
			t.Errorf("case %d should fail", i)
		}
	}
	if !(Incident{Status: StatusAcknowledged}).Open() || (Incident{Status: StatusResolved}).Open() {
		t.Error("Open")
	}
}
