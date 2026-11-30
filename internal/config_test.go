package internal

import (
	"strings"
	"testing"
)

// loadConfigErr runs LoadConfig, converting a panic (a misconfiguration that
// must stop every command before any network call) into a returned error.
func loadConfigErr() (cfg Config, err error) {
	defer func() {
		if r := recover(); r != nil {
			cfg = Config{}
			err, _ = r.(error)
		}
	}()
	cfg = LoadConfig()
	return cfg, nil
}

func TestLoadConfigDefaults(t *testing.T) {
	for _, k := range []string{"AGLOG_URL", "AGLOG_USER", "AGLOG_KEY", "AGLOG_ACCOUNT", "AGLOG_DB"} {
		t.Setenv(k, "")
	}
	cfg := LoadConfig()
	if cfg.URL != "http://127.0.0.1:6363" || cfg.User != "admin" || cfg.Key != "root" ||
		cfg.Account != "admin" || cfg.DB != "agentlog" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadConfigRequiresKeyForNonLoopback(t *testing.T) {
	t.Setenv("AGLOG_URL", "https://db.example.com")
	t.Setenv("AGLOG_KEY", "")
	if _, err := loadConfigErr(); err == nil || !strings.Contains(err.Error(), "AGLOG_KEY is required") {
		t.Fatalf("non-loopback URL without AGLOG_KEY: got %v, want AGLOG_KEY requirement error", err)
	}
	// an explicit key on the same URL is fine
	t.Setenv("AGLOG_KEY", "s3cret")
	if _, err := loadConfigErr(); err != nil {
		t.Fatalf("non-loopback URL with AGLOG_KEY: %v", err)
	}
}

func TestLoadConfigLoopbackKeepsDefaultKey(t *testing.T) {
	for _, u := range []string{"http://127.0.0.1:6363", "http://localhost:6363", "http://[::1]:6363", ""} {
		t.Setenv("AGLOG_URL", u)
		t.Setenv("AGLOG_KEY", "")
		cfg, err := loadConfigErr()
		if err != nil {
			t.Fatalf("AGLOG_URL=%q: %v", u, err)
		}
		if cfg.Key != "root" {
			t.Fatalf("AGLOG_URL=%q: loopback default key lost: %+v", u, cfg)
		}
	}
}

func TestLoadConfigOverrides(t *testing.T) {
	t.Setenv("AGLOG_URL", "http://db.example.com:6363")
	t.Setenv("AGLOG_KEY", "s3cret")
	t.Setenv("AGLOG_DB", "other")
	cfg := LoadConfig()
	if cfg.URL != "http://db.example.com:6363" || cfg.Key != "s3cret" || cfg.DB != "other" {
		t.Fatalf("overrides ignored: %+v", cfg)
	}
}
