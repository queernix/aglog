package internal

import (
	"io"
	"os"
	"strings"
	"time"
)

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// Wire-layer parsing utilities (Engineering standards → Encapsulation):
// str/idOf/typeOf/idList read raw TerminusDB documents and are called ONLY by
// model.go's parse functions, client.go, ApplyLink, and the /doc passthrough.

// str returns m[key] as a string ("" when absent/not a string).
func str(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func idOf(m map[string]any) string   { return str(m, "@id") }
func typeOf(m map[string]any) string { return str(m, "@type") }

// idList returns m[key] as a []string of document ids.
func idList(m map[string]any, key string) []string {
	arr, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// splitCSV splits a comma-separated flag value, trimming blanks.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// readDetail loads a detail payload from a file path, or stdin when "-".
func readDetail(spec string) (string, error) {
	if spec == "" {
		return "", nil
	}
	if spec == "-" {
		b, err := io.ReadAll(os.Stdin)
		return string(b), err
	}
	b, err := os.ReadFile(spec)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func mustGetwd() string {
	d, _ := os.Getwd()
	return d
}
