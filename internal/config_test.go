package internal

import "testing"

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

func TestLoadConfigOverrides(t *testing.T) {
	t.Setenv("AGLOG_URL", "http://db.example.com:6363")
	t.Setenv("AGLOG_KEY", "s3cret")
	t.Setenv("AGLOG_DB", "other")
	cfg := LoadConfig()
	if cfg.URL != "http://db.example.com:6363" || cfg.Key != "s3cret" || cfg.DB != "other" {
		t.Fatalf("overrides ignored: %+v", cfg)
	}
}
