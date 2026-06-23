// Package config loads UpDog's runtime configuration from environment
// variables, applying sensible defaults so the binary runs with zero config.
package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings.
type Config struct {
	Port           string        // HTTP listen port (Render injects PORT)
	Timeout        time.Duration // per-request check timeout
	MaxConcurrency int           // semaphore cap on simultaneous checks
	MaxURLs        int           // maximum URLs accepted from the textarea
	DefaultURLs    []string      // optional prefill so the live demo isn't blank
	UserAgent      string        // User-Agent sent with each check
	AllowPrivate   bool          // allow checks against private/loopback/link-local addresses
}

// Defaults used when an environment variable is unset or invalid.
const (
	defaultPort           = "8080"
	defaultTimeout        = 5 * time.Second
	defaultMaxConcurrency = 50
	defaultMaxURLs        = 50
	defaultUserAgent      = "UpDog/1.0 (+https://up-dog.furtado.dev.br)"
)

// Load reads configuration from the environment.
func Load() Config {
	return Config{
		Port:           getEnv("PORT", defaultPort),
		Timeout:        getDuration("UPDOG_TIMEOUT", defaultTimeout),
		MaxConcurrency: getInt("UPDOG_MAX_CONCURRENCY", defaultMaxConcurrency, 1),
		MaxURLs:        getInt("UPDOG_MAX_URLS", defaultMaxURLs, 1),
		DefaultURLs:    getList("UPDOG_DEFAULT_URLS"),
		UserAgent:      getEnv("UPDOG_USER_AGENT", defaultUserAgent),
		AllowPrivate:   getBool("UPDOG_ALLOW_PRIVATE", false),
	}
}

func getBool(key string, def bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		slog.Warn("invalid bool, using default", "key", key, "value", v, "default", def)
		return def
	}
	return b
}

func getEnv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func getDuration(key string, def time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		slog.Warn("invalid duration, using default", "key", key, "value", v, "default", def)
		return def
	}
	return d
}

func getInt(key string, def, min int) int {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		slog.Warn("invalid integer, using default", "key", key, "value", v, "default", def)
		return def
	}
	if n < min {
		n = min
	}
	return n
}

// getList accepts a comma- or newline-separated value.
func getList(key string) []string {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return nil
	}
	fields := strings.FieldsFunc(v, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	var out []string
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
