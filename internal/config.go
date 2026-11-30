package internal

import (
	"errors"
	"net/url"
	"os"
)

// Config is resolved from environment variables; every value has a local-dev default.
type Config struct {
	URL     string // TerminusDB base URL
	User    string // basic-auth user
	Key     string // basic-auth password
	Account string // TerminusDB organization/account
	DB      string // database name
}

// isLoopbackURL reports whether the server URL points at this machine.
// Anything unparseable counts as non-loopback: fail safe, never guess.
func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

func LoadConfig() Config {
	rawURL := envOr("AGLOG_URL", "http://127.0.0.1:6363")
	// The dev-default key is only acceptable for a loopback server; the
	// root key must never silently apply to a remote URL. LoadConfig has
	// no error return (every command calls it inline), so a fatal
	// misconfiguration stops the process here, before any network call.
	if os.Getenv("AGLOG_KEY") == "" && !isLoopbackURL(rawURL) {
		panic(errors.New("AGLOG_KEY is required when AGLOG_URL points at a non-loopback server"))
	}
	return Config{
		URL:     rawURL,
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
