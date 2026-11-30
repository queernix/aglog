package internal

import "os"

// Config is resolved from environment variables; every value has a local-dev default.
type Config struct {
	URL     string // TerminusDB base URL
	User    string // basic-auth user
	Key     string // basic-auth password
	Account string // TerminusDB organization/account
	DB      string // database name
}

func LoadConfig() Config {
	return Config{
		URL:     envOr("AGLOG_URL", "http://127.0.0.1:6363"),
		User:    envOr("AGLOG_USER", "admin"),
		Key:     envOr("AGLOG_KEY", "root"),
		Account: envOr("AGLOG_ACCOUNT", "admin"),
		DB:      envOr("AGLOG_DB", "agentlog"),
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
