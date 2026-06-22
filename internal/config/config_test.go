package config

import (
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"PORT", "UPDOG_TIMEOUT", "UPDOG_MAX_CONCURRENCY",
		"UPDOG_MAX_URLS", "UPDOG_DEFAULT_URLS", "UPDOG_USER_AGENT",
	} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	cfg := Load()

	if cfg.Port != defaultPort {
		t.Errorf("Port = %q, want %q", cfg.Port, defaultPort)
	}
	if cfg.Timeout != defaultTimeout {
		t.Errorf("Timeout = %v, want %v", cfg.Timeout, defaultTimeout)
	}
	if cfg.MaxConcurrency != defaultMaxConcurrency {
		t.Errorf("MaxConcurrency = %d, want %d", cfg.MaxConcurrency, defaultMaxConcurrency)
	}
	if cfg.MaxURLs != defaultMaxURLs {
		t.Errorf("MaxURLs = %d, want %d", cfg.MaxURLs, defaultMaxURLs)
	}
	if len(cfg.DefaultURLs) != 0 {
		t.Errorf("DefaultURLs = %v, want empty", cfg.DefaultURLs)
	}
}

func TestLoadOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("PORT", "9000")
	t.Setenv("UPDOG_TIMEOUT", "10s")
	t.Setenv("UPDOG_MAX_CONCURRENCY", "8")
	t.Setenv("UPDOG_MAX_URLS", "100")
	t.Setenv("UPDOG_DEFAULT_URLS", "https://a.com, https://b.com\nhttps://c.com")

	cfg := Load()

	if cfg.Port != "9000" {
		t.Errorf("Port = %q, want 9000", cfg.Port)
	}
	if cfg.Timeout != 10*time.Second {
		t.Errorf("Timeout = %v, want 10s", cfg.Timeout)
	}
	if cfg.MaxConcurrency != 8 {
		t.Errorf("MaxConcurrency = %d, want 8", cfg.MaxConcurrency)
	}
	if cfg.MaxURLs != 100 {
		t.Errorf("MaxURLs = %d, want 100", cfg.MaxURLs)
	}
	want := []string{"https://a.com", "https://b.com", "https://c.com"}
	if len(cfg.DefaultURLs) != len(want) {
		t.Fatalf("DefaultURLs = %v, want %v", cfg.DefaultURLs, want)
	}
	for i := range want {
		if cfg.DefaultURLs[i] != want[i] {
			t.Errorf("DefaultURLs[%d] = %q, want %q", i, cfg.DefaultURLs[i], want[i])
		}
	}
}

func TestLoadInvalidFallsBack(t *testing.T) {
	clearEnv(t)
	t.Setenv("UPDOG_TIMEOUT", "not-a-duration")
	t.Setenv("UPDOG_MAX_CONCURRENCY", "abc")

	cfg := Load()

	if cfg.Timeout != defaultTimeout {
		t.Errorf("Timeout = %v, want default %v", cfg.Timeout, defaultTimeout)
	}
	if cfg.MaxConcurrency != defaultMaxConcurrency {
		t.Errorf("MaxConcurrency = %d, want default %d", cfg.MaxConcurrency, defaultMaxConcurrency)
	}
}

func TestGetIntClamps(t *testing.T) {
	clearEnv(t)
	t.Setenv("UPDOG_MAX_CONCURRENCY", "0")

	cfg := Load()

	if cfg.MaxConcurrency != 1 {
		t.Errorf("MaxConcurrency = %d, want clamped to 1", cfg.MaxConcurrency)
	}
}
