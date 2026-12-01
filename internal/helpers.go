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

func timeNowUTCAddDays(days int) string {
	return time.Now().UTC().AddDate(0, 0, days).Format(time.RFC3339)
}

// EnsureAgent returns the Agent id, creating the document when absent.
func EnsureAgent(c *Client, name string) (string, error) {
	id := "Agent/" + Slugify(name)
	_, found, err := c.GetOne(id)
	if err != nil {
		return "", err
	}
	if !found {
		if _, err := c.Post([]map[string]any{{"@type": "Agent", "@id": id, "name": name}}, "aglog", "ensure agent "+name, false); err != nil {
			return "", err
		}
	}
	return id, nil
}

// EnsureProject returns the Project id, creating it when absent (desc only used at creation).
func EnsureProject(c *Client, name, desc string) (string, error) {
	id := "Project/" + Slugify(name)
	_, found, err := c.GetOne(id)
	if err != nil {
		return "", err
	}
	if !found {
		doc := map[string]any{"@type": "Project", "@id": id, "name": name, "started_at": nowUTC()}
		if desc != "" {
			doc["description"] = desc
		}
		if _, err := c.Post([]map[string]any{doc}, "aglog", "ensure project "+name, false); err != nil {
			return "", err
		}
	}
	return id, nil
}

// EnsureConcept returns the Concept id. The Slugify'd label is the @id, so
// differently-capitalized mentions dedupe onto one document and agents
// cannot fork the vocabulary; the ORIGINAL text is stored as the
// human-readable label.
func EnsureConcept(c *Client, label string) (string, error) {
	slug := Slugify(label)
	if slug == "" {
		return "", nil // skip empty labels silently
	}
	id := "Concept/" + slug
	_, found, err := c.GetOne(id)
	if err != nil {
		return "", err
	}
	if !found {
		if _, err := c.Post([]map[string]any{{"@type": "Concept", "@id": id, "label": label}}, "aglog", "ensure concept "+slug, false); err != nil {
			return "", err
		}
	}
	return id, nil
}

// EnsureConcepts ensures a batch and returns their ids.
func EnsureConcepts(c *Client, labels []string) ([]string, error) {
	ids := make([]string, 0, len(labels))
	for _, l := range labels {
		id, err := EnsureConcept(c, l)
		if err != nil {
			return nil, err
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// EnsureArtifact returns the Artifact id, creating it when absent.
func EnsureArtifact(c *Client, path, kind string) (string, error) {
	id := ArtifactID(path)
	_, found, err := c.GetOne(id)
	if err != nil {
		return "", err
	}
	if !found {
		doc := map[string]any{"@type": "Artifact", "@id": id, "path": path, "at": nowUTC()}
		if kind != "" {
			doc["kind"] = kind
		}
		if _, err := c.Post([]map[string]any{doc}, "aglog", "ensure artifact "+path, false); err != nil {
			return "", err
		}
	}
	return id, nil
}

// EnsureAglogQuery pins a versioned reference query document idempotently
// (plan Task 18c): AglogQuery/<name> is created when absent and replaced
// when the stored version or AST differ from the caller's. The repo embeds
// the AST (findings.go) and stays the source of truth — this upsert keeps
// the stored copy current so other implementations can execute or pin it.
func EnsureAglogQuery(c *Client, name string, version int, ast string) error {
	id := "AglogQuery/" + name
	doc, found, err := c.GetOne(id)
	if err != nil {
		return err
	}
	if found {
		if v, ok := doc["version"].(float64); ok && int(v) == version && str(doc, "ast") == ast {
			return nil // already pinned — idempotent
		}
	}
	body := map[string]any{"@type": "AglogQuery", "@id": id, "name": name, "version": version, "ast": ast}
	if found {
		return c.Replace(body, "aglog", "ensure aglog query "+name)
	}
	_, err = c.Post([]map[string]any{body}, "aglog", "ensure aglog query "+name, false)
	return err
}
