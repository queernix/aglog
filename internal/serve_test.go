package internal

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func serveSetup(t *testing.T) *httptest.Server {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--agent", "hermes", "--project", "Serve Test"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "implement", "--summary", "built the api", "--mentions", "terminusdb"}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(BuildMux(NewClient(LoadConfig()), ""))
	t.Cleanup(ts.Close)
	return ts
}

func httpBody(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func httpPostJSON(t *testing.T, url string, payload any) (int, string) {
	t.Helper()
	body, _ := json.Marshal(payload)
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestServeEndpoints(t *testing.T) {
	ts := serveSetup(t)

	// meta
	code, body := httpBody(t, ts.URL+"/api/v1/meta")
	if code != 200 || !strings.Contains(body, `"product": "aglog"`) || !strings.Contains(body, `"up": true`) {
		t.Fatalf("meta: %d %s", code, body)
	}

	// graph
	code, body = httpBody(t, ts.URL+"/api/v1/graph?days=0")
	if code != 200 || !strings.Contains(body, `"Activity"`) || !strings.Contains(body, `"mentions"`) {
		t.Fatalf("graph: %d %s", code, body)
	}
	var g GraphJSON
	if err := json.Unmarshal([]byte(body), &g); err != nil || len(g.Nodes) == 0 || len(g.Links) == 0 {
		t.Fatalf("graph decode: %v %+v", err, g)
	}
	// project filter
	code, body = httpBody(t, ts.URL+"/api/v1/graph?project=Project/serve-test")
	if code != 200 || !strings.Contains(body, "Activity/") {
		t.Fatalf("graph(project): %d %s", code, body)
	}

	// doc + spec §3.1 error shape
	code, body = httpBody(t, ts.URL+"/api/v1/doc?id=Concept/terminusdb")
	if code != 200 || !strings.Contains(body, `"label": "terminusdb"`) {
		t.Fatalf("doc: %d %s", code, body)
	}
	code, body = httpBody(t, ts.URL+"/api/v1/doc?id=Concept/missing")
	if code != 404 || !strings.Contains(body, `"code": "not_found"`) {
		t.Fatalf("doc 404: %d %s", code, body)
	}

	// projects (sorted array — must be [], never null)
	code, body = httpBody(t, ts.URL+"/api/v1/projects")
	if code != 200 || !strings.HasPrefix(strings.TrimSpace(body), "[") || !strings.Contains(body, "Serve Test") {
		t.Fatalf("projects: %d %s", code, body)
	}

	// timeline
	code, body = httpBody(t, ts.URL+"/api/v1/timeline?project=Project/serve-test")
	if code != 200 || !strings.Contains(body, `"activities"`) || !strings.Contains(body, `"sessions"`) {
		t.Fatalf("timeline: %d %s", code, body)
	}

	// workstream markdown
	code, body = httpBody(t, ts.URL+"/api/v1/workstream?project=Project/serve-test")
	if code != 200 || !strings.Contains(body, "# Workstream: Serve Test") {
		t.Fatalf("workstream: %d %s", code, body)
	}

	// review findings
	code, body = httpBody(t, ts.URL+"/api/v1/review?days=7")
	if code != 200 || !strings.Contains(body, `"findings"`) || !strings.Contains(body, `"counts"`) {
		t.Fatalf("review: %d %s", code, body)
	}

	// link POST round-trip (spec §3.2 /link — the only write)
	acts, err := NewClient(LoadConfig()).Activities()
	if err != nil || len(acts) == 0 {
		t.Fatalf("activities: %v %v", acts, err)
	}
	conceptID, err := EnsureConcept(NewClient(LoadConfig()), "serve-test-concept")
	if err != nil {
		t.Fatal(err)
	}
	code, body = httpPostJSON(t, ts.URL+"/api/v1/link", map[string]string{
		"subject": acts[0].ID(), "predicate": "mentions", "object": conceptID, "author": "desktop",
	})
	if code != 200 || !strings.Contains(body, `"result": "linked"`) {
		t.Fatalf("link: %d %s", code, body)
	}
	code, body = httpPostJSON(t, ts.URL+"/api/v1/link", map[string]string{ // idempotent
		"subject": acts[0].ID(), "predicate": "mentions", "object": conceptID,
	})
	if code != 200 || !strings.Contains(body, `"result": "already_linked"`) {
		t.Fatalf("link dedupe: %d %s", code, body)
	}
	code, body = httpPostJSON(t, ts.URL+"/api/v1/link", map[string]string{ // whitelist
		"subject": acts[0].ID(), "predicate": "hates", "object": conceptID,
	})
	if code != 400 || !strings.Contains(body, `"code": "predicate_not_allowed"`) {
		t.Fatalf("link whitelist: %d %s", code, body)
	}
	code, body = httpPostJSON(t, ts.URL+"/api/v1/link", map[string]string{ // missing object
		"subject": acts[0].ID(), "predicate": "mentions", "object": "Concept/does-not-exist",
	})
	if code != 404 || !strings.Contains(body, `"code": "not_found"`) {
		t.Fatalf("link 404: %d %s", code, body)
	}

	// bearer token gate (spec §3.1)
	tsAuth := httptest.NewServer(BuildMux(NewClient(LoadConfig()), "sekrit"))
	defer tsAuth.Close()
	code, _ = httpBody(t, tsAuth.URL+"/api/v1/meta")
	if code != 401 {
		t.Fatalf("token gate: %d", code)
	}
}

// TestReviewDefaultWindow pins the /review default window (spec §3.2:
// days defaults to 7 — the same default as the CLI's `aglog review`).
func TestReviewDefaultWindow(t *testing.T) {
	ts := serveSetup(t)
	code, body := httpBody(t, ts.URL+"/api/v1/review")
	if code != 200 || !strings.Contains(body, `"window_days": 7`) {
		t.Fatalf("review default window: %d %s", code, body)
	}
}

// TestWriteFixtures regenerates the Desktop API conformance fixtures
// (spec §3.3). Deterministic: in-memory documents, fixed clock, no server.
// Run: AGLOG_WRITE_FIXTURES=1 go test ./internal/ -run TestWriteFixtures
func TestWriteFixtures(t *testing.T) {
	if os.Getenv("AGLOG_WRITE_FIXTURES") == "" {
		t.Skip("set AGLOG_WRITE_FIXTURES=1 to regenerate Desktop API fixtures")
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	projects := []Project{parseProject(map[string]any{"@id": "Project/xdmod", "name": "xdmod", "description": "portal"})}
	sessions := []Session{parseSession(map[string]any{"@id": "Session/s1", "agent": "Agent/hermes",
		"project": "Project/xdmod", "started_at": "2026-11-29T09:00:00Z", "summary": "debugging"})}
	activities := []Activity{parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix",
		"summary": "fixed parser regex", "at": "2026-11-29T10:00:00Z", "session": "Session/s1",
		"mentions": []any{"Concept/sacct"}, "produced": []any{}})}
	knowledge := []Knowledge{parseKnowledge(map[string]any{"@id": "Knowledge/k1",
		"statement": "ElapsedRaw is seconds", "at": "2026-11-29T10:05:00Z",
		"discovered_in": "Activity/a1", "about": []any{}})}
	concepts := []Concept{parseConcept(map[string]any{"@id": "Concept/sacct", "label": "sacct"})}
	agents := []Agent{parseAgent(map[string]any{"@id": "Agent/hermes", "name": "hermes"})}

	dir := filepath.Join("..", "spec", "fixtures", "v1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, v any) {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRaw := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Error fixtures are derived from errorEnvelope — the same construction
	// writeErr uses — with the exact messages the handlers emit (fidelity).
	_, predErr := ApplyLink(nil, "Activity/a1", "hates", "Concept/sacct", "")
	if predErr == nil {
		t.Fatal("expected unknown-predicate error for fixture message")
	}

	// Full §3.3 inventory.
	write("meta.json", map[string]any{"product": "aglog", "version": aglogVersion, "api": 1, "database": "admin/agentlog", "up": true})
	write("graph.json", BuildGraph(agents, projects, sessions, activities, knowledge, concepts, nil))
	write("graph-empty.json", BuildGraph(nil, nil, nil, nil, nil, nil, nil))
	write("doc.json", map[string]any{"@type": "Concept", "@id": "Concept/sacct", "label": "sacct"})
	write("projects.json", buildProjectsList(projects))
	write("timeline.json", WorkstreamData{Project: projects[0], Sessions: sessions, Activities: activities, Knowledge: knowledge})
	// workstream.md is the one non-JSON golden (byte-wise compare). The live
	// handler's "generated <RFC3339>" stamp is wall-clock; pin it to the fixed
	// fixture clock so regeneration is byte-identical (spec §3.3 fixed clock).
	md := regexp.MustCompile(`generated \S+`).ReplaceAllString(
		RenderWorkstream(projects[0], sessions, activities, knowledge),
		"generated "+now.Format(time.RFC3339))
	writeRaw("workstream.md", []byte(md))
	write("review.json", BuildReviewFindings(projects, sessions, activities, knowledge, concepts, now, 7))
	write("link.json", map[string]string{"result": "linked"})
	write("error-not-found.json", errorEnvelope("not_found", "Concept/missing not found"))
	write("error-bad-request.json", errorEnvelope("bad_request", "id parameter required"))
	write("error-unauthorized.json", errorEnvelope("unauthorized", "missing or invalid bearer token"))
	write("error-predicate-not-allowed.json", errorEnvelope("predicate_not_allowed", predErr.Error()))
	t.Logf("fixtures written to %s", dir)
}
