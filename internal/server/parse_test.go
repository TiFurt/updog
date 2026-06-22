package server

import (
	"reflect"
	"testing"
)

func TestParseURLs(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		max          int
		wantClean    []string
		wantRejected int
	}{
		{
			name:      "defaults scheme to https",
			raw:       "example.com",
			max:       10,
			wantClean: []string{"https://example.com"},
		},
		{
			name:      "keeps explicit http",
			raw:       "http://example.com",
			max:       10,
			wantClean: []string{"http://example.com"},
		},
		{
			name:      "skips blank lines and trims whitespace",
			raw:       "  example.com  \n\n  \nhttps://b.com\n",
			max:       10,
			wantClean: []string{"https://example.com", "https://b.com"},
		},
		{
			name:      "dedupes case-insensitively, preserving first-seen order",
			raw:       "https://A.com\nhttps://a.com\nhttps://b.com",
			max:       10,
			wantClean: []string{"https://A.com", "https://b.com"},
		},
		{
			name:         "rejects non-http scheme",
			raw:          "ftp://files.example.com",
			max:          10,
			wantClean:    nil,
			wantRejected: 1,
		},
		{
			name:         "caps and reports overflow",
			raw:          "a.com\nb.com\nc.com",
			max:          2,
			wantClean:    []string{"https://a.com", "https://b.com"},
			wantRejected: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clean, rejected := ParseURLs(tt.raw, tt.max)
			if !reflect.DeepEqual(clean, tt.wantClean) {
				t.Errorf("clean = %v, want %v", clean, tt.wantClean)
			}
			if len(rejected) != tt.wantRejected {
				t.Errorf("rejected = %d (%v), want %d", len(rejected), rejected, tt.wantRejected)
			}
		})
	}
}
