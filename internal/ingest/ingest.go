// Package ingest turns webhook bodies from monitoring tools into Events.
//
// Most tools are handled by the generic field mapper driven by an embedded
// YAML preset (presets/*.yaml). Orgs can use any preset as-is, override
// some of its fields, or write a full mapping for a tool we do not ship.
// CloudWatch via SNS needs code (JSON inside JSON + subscription handshake).
//
//	POST /hooks/{integration}/{token}
//	        │ body ≤ 1 MiB
//	        ▼
//	Parser.Parse ──► []model.Event ──► (server) redact → route → store
package ingest

import (
	"net/http"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

// Result is what a parser extracted from one request.
type Result struct {
	Events []model.Event
	// ConfirmURL is set when the source asks us to confirm a subscription
	// (AWS SNS). The server fetches it with ConfirmSubscription.
	ConfirmURL string
}

// Parser handles one integration's webhook bodies.
type Parser interface {
	Parse(body []byte, header http.Header) (Result, error)
}

// Build returns the parser for a configured integration.
// Every event it returns has Integration and Source set, a non-empty
// DedupKey (falling back to a hash of integration+title) and passes
// model.Event.Validate.
func Build(in config.Integration) (Parser, error) {
	return build(in)
}

// Presets lists the built-in integration types, sorted.
func Presets() []string { return presetNames() }
