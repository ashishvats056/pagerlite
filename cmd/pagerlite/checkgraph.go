package main

import (
	"fmt"
	"strconv"
	"strings"

	"pagerlite/internal/config"
	"pagerlite/internal/notify"
)

// graphVersionWarnings flags whatsapp_cloud channels pinned to a Graph API
// version older than pagerlite's default. Meta retires each version about
// two years after its release, and sends then fail.
func graphVersionWarnings(cfg *config.Config) []string {
	var out []string
	def := graphMajor(notify.WhatsAppCloudAPIVersion)
	for name, ch := range cfg.Channels {
		if ch.Type != "whatsapp_cloud" {
			continue
		}
		v, _ := ch.Settings["api_version"].(string)
		if v == "" || graphMajor(v) >= def {
			continue
		}
		out = append(out, fmt.Sprintf("channel %q pins api_version %s, older than the default %s; Meta retires "+
			"each Graph API version about two years after release and sends then fail "+
			"(dates: https://developers.facebook.com/docs/graph-api/changelog). Remove api_version to use the default",
			name, v, notify.WhatsAppCloudAPIVersion))
	}
	return out
}

// graphMajor reads 21 from "v21.0"; anything else is 0.
func graphMajor(v string) int {
	major, _, _ := strings.Cut(strings.TrimPrefix(v, "v"), ".")
	n, _ := strconv.Atoi(major)
	return n
}
