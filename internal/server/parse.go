// Package server exposes UpDog's HTTP handlers and the URL-list parsing they
// depend on.
package server

import (
	"net/url"
	"strconv"
	"strings"
)

// Rejection records a textarea line that was not accepted, with the reason, so
// the UI can show the user why instead of silently dropping it.
type Rejection struct {
	Line   string `json:"line"`
	Reason string `json:"reason"`
}

// ParseURLs normalizes a raw newline-separated list into a clean, deduplicated,
// capped slice of http(s) URLs. Lines with no scheme default to https. Any line
// that is rejected — bad scheme, no host, or over the cap — is returned in
// rejected with a human-readable reason rather than silently discarded.
func ParseURLs(raw string, max int) (clean []string, rejected []Rejection) {
	seen := make(map[string]bool)

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		candidate := line
		if !strings.Contains(candidate, "://") {
			candidate = "https://" + candidate // users paste "example.com"
		}

		u, err := url.Parse(candidate)
		if err != nil {
			rejected = append(rejected, Rejection{Line: line, Reason: "not a valid URL"})
			continue
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			rejected = append(rejected, Rejection{Line: line, Reason: "only http and https are supported"})
			continue
		}
		if u.Host == "" {
			rejected = append(rejected, Rejection{Line: line, Reason: "missing host"})
			continue
		}

		// Dedup on a normalized key: host and scheme are case-insensitive, but
		// the path and query are not, so /Page and /page stay distinct.
		key := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + u.EscapedPath()
		if u.RawQuery != "" {
			key += "?" + u.RawQuery
		}
		if seen[key] {
			continue // duplicate; skip without a noisy rejection
		}
		seen[key] = true

		if len(clean) >= max {
			rejected = append(rejected, Rejection{Line: line, Reason: "exceeds the limit of " + strconv.Itoa(max)})
			continue
		}
		clean = append(clean, candidate)
	}

	return clean, rejected
}
