package internal

import (
	"errors"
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

// createRaceDoc recovers a lost Ensure* create race (plan Task 18d): two
// agents GetOne→Post the same id, both miss, both Post — the loser's Post
// fails with ErrDuplicateDocument (api:DocumentIdAlreadyExists). This
// performs the SINGLE re-read that resolves the race: ok=true means the
// winner's document is now visible and postErr is resolved; ok=false means
// postErr is not a duplicate (a real error) or the re-read could not see
// the document — the caller must surface the original error. No retries
// beyond this one re-read; no sleeps.
func createRaceDoc(c *Client, id string, postErr error) (map[string]any, bool) {
	if !errors.Is(postErr, ErrDuplicateDocument) {
		return nil, false
	}
	doc, found, err := c.GetOne(id)
	if err != nil || !found {
		return nil, false
	}
	return doc, true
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
			if _, won := createRaceDoc(c, id, err); !won {
				return "", err
			}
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
			if _, won := createRaceDoc(c, id, err); !won {
				return "", err
			}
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
			if _, won := createRaceDoc(c, id, err); !won {
				return "", err
			}
		}
	}
	return id, nil
}

// EnsureRepository returns the Repository id (Repository/<slug>), creating
// the document when absent (plan Task 18e). The name is Slugified to the
// canonical slug — the Lexical key and the join key — so differently-written
// names dedupe onto one node. remote/path follow EnsureAglogQuery's
// Replace-on-drift semantics with one refinement, pinned by test: a
// NON-EMPTY argument overwrites a differing stored value; an EMPTY argument
// LEAVES the stored value alone (PUT replaces wholesale, so an empty-side
// drift merge re-sends the stored value). Re-running with no optional flags
// is therefore always a no-op and never erases stored remote/path.
func EnsureRepository(c *Client, name, remote, path string) (string, error) {
	slug := Slugify(name)
	if slug == "" {
		return "", errors.New("ensure repository: name is empty")
	}
	id := "Repository/" + slug
	doc, found, err := c.GetOne(id)
	if err != nil {
		return "", err
	}
	if !found {
		if _, err := c.Post([]map[string]any{repositoryBody(id, slug, remote, path)}, "aglog", "ensure repository "+slug, false); err != nil {
			// Lost a create race with another agent ensuring the same repo:
			// one re-read, then the drift merge runs against the winner's doc.
			d, won := createRaceDoc(c, id, err)
			if !won {
				return "", err
			}
			doc = d
		} else {
			return id, nil
		}
	}
	if body := repositoryDriftBody(doc, id, slug, remote, path); body != nil {
		if err := c.Replace(body, "aglog", "ensure repository "+slug); err != nil {
			return "", err
		}
	}
	return id, nil
}

// repositoryDriftBody returns the full Repository replacement body when a
// non-empty remote/path argument differs from the stored document, or nil
// when no replacement is needed. Empty arguments PRESERVE stored values
// in the body (the documented empty-arg rule: a re-run without optional
// flags never erases data). Shared by EnsureRepository (immediate
// Replace) and the write batch (residual Replace after the event's
// single insert commit — a Replace cannot ride an array POST).
func repositoryDriftBody(doc map[string]any, id, slug, remote, path string) map[string]any {
	if (remote != "" && str(doc, "remote") != remote) || (path != "" && str(doc, "path") != path) {
		body := repositoryBody(id, slug, remote, path)
		if remote == "" && str(doc, "remote") != "" {
			body["remote"] = str(doc, "remote")
		}
		if path == "" && str(doc, "path") != "" {
			body["path"] = str(doc, "path")
		}
		return body
	}
	return nil
}

// repositoryBody builds a Repository payload with only the non-empty
// optional fields present.
func repositoryBody(id, slug, remote, path string) map[string]any {
	body := map[string]any{"@type": "Repository", "@id": id, "name": slug}
	if remote != "" {
		body["remote"] = remote
	}
	if path != "" {
		body["path"] = path
	}
	return body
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
	if _, err := c.Post([]map[string]any{body}, "aglog", "ensure aglog query "+name, false); err != nil {
		// Lost a create race with another agent pinning the same query: one
		// re-read, then re-apply the drift logic on the winner's document.
		doc, won := createRaceDoc(c, id, err)
		if !won {
			return err
		}
		if v, ok := doc["version"].(float64); ok && int(v) == version && str(doc, "ast") == ast {
			return nil // the winner pinned the identical document — idempotent
		}
		return c.Replace(body, "aglog", "ensure aglog query "+name)
	}
	return nil
}
