package internal

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestScoreText(t *testing.T) {
	if got := ScoreText("Sacct ElapsedRaw is seconds", []string{"sacct", "seconds"}); got != 2 {
		t.Fatalf("score=%d", got)
	}
	if got := ScoreText("nothing here", []string{"sacct"}); got != 0 {
		t.Fatalf("score=%d", got)
	}
}

func TestContextReport(t *testing.T) {
	concepts := []Concept{
		parseConcept(map[string]any{"@id": "Concept/sacct", "label": "sacct"}),
		parseConcept(map[string]any{"@id": "Concept/cert-manager", "label": "cert-manager"}),
	}
	knowledge := []Knowledge{
		parseKnowledge(map[string]any{"@id": "Knowledge/k1", "statement": "sacct ElapsedRaw is seconds",
			"at": "2026-11-30T10:00:00Z", "about": []any{"Concept/sacct"}}),
		parseKnowledge(map[string]any{"@id": "Knowledge/k2", "statement": "unrelated lesson",
			"at": "2026-11-30T11:00:00Z"}),
	}
	activities := []Activity{
		parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix",
			"summary": "fixed sacct regex guard", "at": "2026-11-30T09:00:00Z"}),
	}
	out := ContextReport(knowledge, activities, concepts, []string{"sacct"}, 10, nil)
	if !strings.Contains(out, "sacct ElapsedRaw is seconds") || !strings.Contains(out, "fixed sacct regex guard") {
		t.Fatalf("missing expected hits:\n%s", out)
	}
	if strings.Contains(out, "unrelated lesson") {
		t.Fatalf("non-match leaked into report:\n%s", out)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestContextPositionalThenFlag pins the documented usage
// `aglog context "query terms" --count 3`: Go's flag package stops at the
// first non-flag argument, so the command must rotate the leading query
// positional behind the flags (same fix as CmdKnow). Both argument orders
// must parse; zero or two positionals must still be a usage error.
func TestContextPositionalThenFlag(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Context Flag Order"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdKnow([]string{"TerminusDB serves the agent log on 6363", "--about", "terminusdb"}); err != nil {
		t.Fatal(err)
	}

	// query first, flag after — the documented usage
	var out string
	out = captureStdout(t, func() {
		if err := CmdContext([]string{"terminusdb", "--count", "3"}); err != nil {
			t.Errorf("context (positional then flag): %v", err)
		}
	})
	if !strings.Contains(out, "TerminusDB serves the agent log on 6363") {
		t.Errorf("positional-then-flag run missing seeded hit:\n%s", out)
	}

	// flags first must keep working
	out = captureStdout(t, func() {
		if err := CmdContext([]string{"--count", "3", "terminusdb"}); err != nil {
			t.Errorf("context (flag then positional): %v", err)
		}
	})
	if !strings.Contains(out, "TerminusDB serves the agent log on 6363") {
		t.Errorf("flag-then-positional run missing seeded hit:\n%s", out)
	}

	// guards: zero positionals / two positionals stay usage errors
	if err := CmdContext([]string{"--count", "3"}); err == nil || !strings.Contains(err.Error(), "usage: aglog context") {
		t.Errorf("zero positionals: err=%v, want usage error", err)
	}
	if err := CmdContext([]string{"terminusdb", "extra", "--count", "3"}); err == nil || !strings.Contains(err.Error(), "usage: aglog context") {
		t.Errorf("two positionals: err=%v, want usage error", err)
	}
}

// contextStubServer fakes the TerminusDB endpoints contextDocs touches:
// /api/search (configurable), /api/document?id=... (GetOne) and
// /api/document?type=... (List). It records every document list request so
// tests can prove which path ran.
type contextStub struct {
	searchStatus int               // 200 or an error status
	searchHits   string            // JSON body for /api/search
	docs         map[string][]byte // id -> single-doc JSON (GetOne)
	lists        map[string][]byte // type -> list JSON
	listCalls    map[string]int    // type -> call count
	searchCalls  int
}

func newContextStub() *contextStub {
	return &contextStub{searchStatus: 200, listCalls: map[string]int{}}
}

func (s *contextStub) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search/admin/db1":
			s.searchCalls++
			if s.searchStatus != 200 {
				http.Error(w, `{"api:message":"no vectorizer"}`, s.searchStatus)
				return
			}
			io.WriteString(w, s.searchHits)
		case r.URL.Path == "/api/document/admin/db1" && r.URL.Query().Get("id") != "":
			id := r.URL.Query().Get("id")
			doc, ok := s.docs[id]
			if !ok {
				io.WriteString(w, `[]`)
				return
			}
			io.WriteString(w, "["+string(doc)+"]")
		case r.URL.Path == "/api/document/admin/db1":
			docType := r.URL.Query().Get("type")
			s.listCalls[docType]++
			io.WriteString(w, string(s.lists[docType]))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
}

func searchStubClient(ts *httptest.Server) *Client {
	return NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
}

// TestContextDocsSearchPath pins the transition logic: when /api/search
// answers, candidates come from the search hits (fetched via GetOne) and the
// Knowledge/Activity lists are NOT fetched. Concepts are always listed
// (ContextReport needs every label). Rendered output keeps the exact
// ContextReport shape.
func TestContextDocsSearchPath(t *testing.T) {
	stub := newContextStub()
	stub.searchHits = `[{"id":"Knowledge/k1","distance":0.1},{"id":"Activity/a1","distance":0.3}]`
	stub.docs = map[string][]byte{
		"Knowledge/k1": []byte(`{"@type":"Knowledge","@id":"Knowledge/k1","statement":"searchterm lesson","at":"2026-11-30T10:00:00Z","about":[]}`),
		"Activity/a1":  []byte(`{"@type":"Activity","@id":"Activity/a1","kind":"fix","summary":"searchterm act","at":"2026-11-30T09:00:00Z"}`),
	}
	stub.lists = map[string][]byte{
		"Concept": []byte(`[{"@type":"Concept","@id":"Concept/c1","label":"searchterm"}]`),
		// the fallback lists must not be served on this path; if requested the
		// test fails on the listCalls assertion below.
	}
	ts := stub.server(t)
	defer ts.Close()

	knowledge, activities, concepts, dist, err := contextDocs(searchStubClient(ts), "searchterm", 3)
	if err != nil {
		t.Fatal(err)
	}
	if stub.searchCalls != 1 {
		t.Fatalf("expected exactly 1 search call, got %d", stub.searchCalls)
	}
	if stub.listCalls["Knowledge"] != 0 || stub.listCalls["Activity"] != 0 {
		t.Fatalf("search path must not list Knowledge/Activity: %v", stub.listCalls)
	}
	if stub.listCalls["Concept"] != 1 {
		t.Fatalf("concepts must still be listed for labels: %v", stub.listCalls)
	}
	if len(knowledge) != 1 || knowledge[0].Statement() != "searchterm lesson" {
		t.Fatalf("knowledge from search hits: %+v", knowledge)
	}
	if len(activities) != 1 || activities[0].Summary() != "searchterm act" {
		t.Fatalf("activities from search hits: %+v", activities)
	}
	if len(concepts) != 1 {
		t.Fatalf("concepts: %+v", concepts)
	}
	// the rendered report keeps its exact shape
	out := ContextReport(knowledge, activities, concepts, []string{"searchterm"}, 3, dist)
	if !strings.Contains(out, "## Knowledge\n- [Knowledge/k1] searchterm lesson") ||
		!strings.Contains(out, "## Activities\n- [Activity/a1] fix: searchterm act") {
		t.Fatalf("rendered report shape changed:\n%s", out)
	}
}

// TestContextReportTermPathByteIdentity pins the F1 constraint: the pure
// term path (nil searchDist) must render byte-identically to the
// pre-search renderer. The golden below was captured from the ORIGINAL
// implementation (git worktree at 64a61b1, before the search-signal
// parameter existed) run on this exact corpus — any byte is a regression.
// The corpus exercises every term-path behavior: score ranking, the
// recency tiebreak between equal scores, about-label rendering, the
// zero-score drop (k2/a2) and the limit cap (k4 scores but is cut).
func TestContextReportTermPathByteIdentity(t *testing.T) {
	concepts := []Concept{
		parseConcept(map[string]any{"@id": "Concept/sacct", "label": "sacct"}),
		parseConcept(map[string]any{"@id": "Concept/cert-manager", "label": "cert-manager"}),
	}
	knowledge := []Knowledge{
		parseKnowledge(map[string]any{"@id": "Knowledge/k1", "statement": "sacct ElapsedRaw is seconds",
			"at": "2026-11-30T10:00:00Z", "about": []any{"Concept/sacct"}}),
		parseKnowledge(map[string]any{"@id": "Knowledge/k2", "statement": "unrelated lesson",
			"at": "2026-11-30T11:00:00Z"}),
		parseKnowledge(map[string]any{"@id": "Knowledge/k3", "statement": "sacct retry guard lesson",
			"detail": "guard the regex", "at": "2026-11-29T09:00:00Z"}),
		parseKnowledge(map[string]any{"@id": "Knowledge/k4", "statement": "sacct low-score lesson",
			"at": "2026-11-28T09:00:00Z"}),
	}
	activities := []Activity{
		parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix", "summary": "fixed sacct regex guard",
			"at": "2026-11-30T09:00:00Z"}),
		parseActivity(map[string]any{"@id": "Activity/a2", "kind": "deploy", "summary": "deployed terminusdb",
			"at": "2026-11-30T12:00:00Z"}),
		parseActivity(map[string]any{"@id": "Activity/a3", "kind": "fix", "summary": "sacct guard followup",
			"at": "2026-11-30T08:30:00Z"}),
	}
	const golden = "## Knowledge\n" +
		"- [Knowledge/k1] sacct ElapsedRaw is seconds (about: sacct; 2026-11-30T10:00:00Z)\n" +
		"- [Knowledge/k3] sacct retry guard lesson (about: ; 2026-11-29T09:00:00Z)\n" +
		"## Activities\n" +
		"- [Activity/a1] fix: fixed sacct regex guard (2026-11-30T09:00:00Z)\n" +
		"- [Activity/a3] fix: sacct guard followup (2026-11-30T08:30:00Z)\n"
	if out := ContextReport(knowledge, activities, concepts, []string{"sacct", "guard"}, 2, nil); out != golden {
		t.Fatalf("term path drifted from the pre-search golden:\n got: %q\nwant: %q", out, golden)
	}
}

// TestContextRendersZeroTermScoreSearchHit pins the F1 fix: on the search
// path, a hit whose statement shares NO term with the query (a semantic-only
// match, e.g. "bad weather crossing availability" → "harbor bridge ... severe
// storms") must still render. The term path would drop it (score 0); only the
// search path can produce it, so this is the deterministic stub twin of the
// harbor-bridge live gate in TestContextSearchPathLive.
func TestContextRendersZeroTermScoreSearchHit(t *testing.T) {
	stub := newContextStub()
	stub.searchHits = `[{"id":"Knowledge/k1","distance":0.35}]`
	stub.docs = map[string][]byte{
		"Knowledge/k1": []byte(`{"@type":"Knowledge","@id":"Knowledge/k1","statement":"The harbor bridge closes during severe storms for safety","at":"2026-11-30T10:00:00Z","about":[]}`),
	}
	stub.lists = map[string][]byte{
		"Concept": []byte(`[]`),
	}
	ts := stub.server(t)
	defer ts.Close()

	knowledge, activities, concepts, dist, err := contextDocs(searchStubClient(ts), "stormy weather passage", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(knowledge) != 1 || knowledge[0].Statement() != "The harbor bridge closes during severe storms for safety" {
		t.Fatalf("knowledge from search hits: %+v", knowledge)
	}
	// zero term overlap with "stormy weather passage" — the renderer must
	// still surface it because it arrived as a search hit.
	out := ContextReport(knowledge, activities, concepts, []string{"stormy", "weather", "passage"}, 3, dist)
	if !strings.Contains(out, "## Knowledge\n- [Knowledge/k1] The harbor bridge closes during severe storms for safety") {
		t.Fatalf("semantic-only search hit (term score 0) missing from report:\n%q", out)
	}
}

// TestContextDocsFallbackOnSearchError pins the fallback: when /api/search
// errors (this stack: no vectorizer schema, so 500), contextDocs falls back
// to the full Knowledge/Activity lists — the pre-search behavior.
func TestContextDocsFallbackOnSearchError(t *testing.T) {
	stub := newContextStub()
	stub.searchStatus = http.StatusInternalServerError
	stub.lists = map[string][]byte{
		"Knowledge": []byte(`[{"@type":"Knowledge","@id":"Knowledge/k1","statement":"fallback term lesson","at":"2026-11-30T10:00:00Z","about":[]}]`),
		"Activity":  []byte(`[{"@type":"Activity","@id":"Activity/a1","kind":"fix","summary":"fallback term act","at":"2026-11-30T09:00:00Z"}]`),
		"Concept":   []byte(`[{"@type":"Concept","@id":"Concept/c1","label":"term"}]`),
	}
	ts := stub.server(t)
	defer ts.Close()

	knowledge, activities, concepts, dist, err := contextDocs(searchStubClient(ts), "term", 3)
	if err != nil {
		t.Fatal(err)
	}
	if stub.searchCalls != 1 {
		t.Fatalf("search must be attempted before falling back: %d calls", stub.searchCalls)
	}
	if stub.listCalls["Knowledge"] != 1 || stub.listCalls["Activity"] != 1 {
		t.Fatalf("fallback must list Knowledge/Activity: %v", stub.listCalls)
	}
	if len(knowledge) != 1 || knowledge[0].Statement() != "fallback term lesson" {
		t.Fatalf("knowledge from fallback lists: %+v", knowledge)
	}
	if len(activities) != 1 || activities[0].Summary() != "fallback term act" {
		t.Fatalf("activities from fallback lists: %+v", activities)
	}
	if len(concepts) != 1 {
		t.Fatalf("concepts: %+v", concepts)
	}
	out := ContextReport(knowledge, activities, concepts, []string{"term"}, 3, dist)
	if !strings.Contains(out, "fallback term lesson") || !strings.Contains(out, "fallback term act") {
		t.Fatalf("fallback report missing hits:\n%s", out)
	}
}

// TestContextDocsFallbackOnEmptySearch pins the index-lag case: /api/search
// answers HTTP 200 with an EMPTY hits array (the just-committed document is
// not in the vector index yet — catch-up in progress). contextDocs must
// treat that as "search has nothing usable" and fall back to the full
// Knowledge/Activity term path, exactly like a search error.
func TestContextDocsFallbackOnEmptySearch(t *testing.T) {
	stub := newContextStub()
	stub.searchHits = `[]` // HTTP 200, zero hits: index lag, not an error
	stub.lists = map[string][]byte{
		"Knowledge": []byte(`[{"@type":"Knowledge","@id":"Knowledge/k1","statement":"lag term lesson","at":"2026-11-30T10:00:00Z","about":[]}]`),
		"Activity":  []byte(`[{"@type":"Activity","@id":"Activity/a1","kind":"fix","summary":"lag term act","at":"2026-11-30T09:00:00Z"}]`),
		"Concept":   []byte(`[{"@type":"Concept","@id":"Concept/c1","label":"term"}]`),
	}
	ts := stub.server(t)
	defer ts.Close()

	knowledge, activities, concepts, dist, err := contextDocs(searchStubClient(ts), "term", 3)
	if err != nil {
		t.Fatal(err)
	}
	if stub.searchCalls != 1 {
		t.Fatalf("search must be attempted before falling back: %d calls", stub.searchCalls)
	}
	if stub.listCalls["Knowledge"] != 1 || stub.listCalls["Activity"] != 1 {
		t.Fatalf("empty search must fall back to Knowledge/Activity lists: %v", stub.listCalls)
	}
	if len(knowledge) != 1 || knowledge[0].Statement() != "lag term lesson" {
		t.Fatalf("knowledge from fallback lists after empty search: %+v", knowledge)
	}
	if len(activities) != 1 || activities[0].Summary() != "lag term act" {
		t.Fatalf("activities from fallback lists after empty search: %+v", activities)
	}
	if len(concepts) != 1 {
		t.Fatalf("concepts: %+v", concepts)
	}
	out := ContextReport(knowledge, activities, concepts, []string{"term"}, 3, dist)
	if !strings.Contains(out, "## Knowledge\n- [Knowledge/k1] lag term lesson") ||
		!strings.Contains(out, "## Activities\n- [Activity/a1] fix: lag term act") {
		t.Fatalf("fallback report after empty search missing hits:\n%s", out)
	}
}

// TestContextSearchFallbackLive covers the stack where search is NOT
// available (no vectorizer schema / embedding endpoint): /api/search errors
// and `aglog context` must behave exactly as before. On a vector-enabled
// stack this test self-skips — TestContextSearchPathLive is the inverse.
func TestContextSearchFallbackLive(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Context Search Fallback"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdKnow([]string{"TerminusDB serves the agent log on 6363", "--about", "terminusdb"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	_, serr := c.Search("terminusdb", SearchHybrid, []string{"Knowledge", "Activity"}, 6)
	if serr == nil {
		t.Skip("search is available on this stack — the live fallback path is not the one under test")
	}
	// search unavailable → CmdContext must render through the fallback,
	// byte-for-byte the pre-search behavior (seeded hit present).
	out := captureStdout(t, func() {
		if err := CmdContext([]string{"terminusdb", "--count", "3"}); err != nil {
			t.Errorf("CmdContext: %v", err)
		}
	})
	if !strings.Contains(out, "TerminusDB serves the agent log on 6363") {
		t.Fatalf("fallback run missing seeded hit:\n%s", out)
	}
}

// TestContextSearchPathLive proves the search seam is live on a vector-enabled
// stack — the inverse of TestContextSearchFallbackLive. The seeded lesson
// shares ZERO terms with the context query, so only the /api/search path can
// surface it (the term path scores it 0 and drops it): a rendered hit
// discriminates the search path, not just the fallback boundary. contextDocs
// falls back on a search error OR an empty result, so the run below (search
// answered with the seeded hit) took the search path. Skips when search is
// unavailable (the fallback test covers that stack).
func TestContextSearchPathLive(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Context Search Live"}); err != nil {
		t.Fatal(err)
	}
	const seeded = "The harbor bridge closes during severe storms for safety"
	if err := CmdKnow([]string{seeded, "--about", "harbor-bridge"}); err != nil {
		t.Fatal(err)
	}

	c := NewClient(LoadConfig())
	// Docs: a freshly committed document indexes asynchronously; the first
	// search can be empty while the catch-up runs. Retry a bounded window.
	const query = "bad weather crossing availability"
	var hitID string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		hits, err := c.Search(query, SearchHybrid, []string{"Knowledge", "Activity"}, 6)
		if err != nil {
			t.Skipf("search unavailable on this stack (%v) — vector stack required", err)
		}
		for _, h := range hits {
			if !strings.HasPrefix(h.ID, "Knowledge/") {
				continue
			}
			raw, found, err := c.GetOne(h.ID)
			if err != nil || !found {
				continue
			}
			if str(raw, "statement") == seeded {
				hitID = h.ID
				break
			}
		}
		if hitID != "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if hitID == "" {
		t.Fatal("seeded lesson not in hybrid search hits after 30s (index catch-up)")
	}

	// fts mode must answer too — the seam is real, not vector-only. (A
	// semantic-only query may legitimately return zero fts hits; answering
	// HTTP 200 is what matters.)
	if _, err := c.Search(query, SearchFTS, []string{"Knowledge", "Activity"}, 6); err != nil {
		t.Fatalf("fts search failed after hybrid succeeded: %v", err)
	}

	// CmdContext must render the seeded hit via the search path — the query
	// shares no term with the statement, so a render here can ONLY come from
	// /api/search (this is the harbor-bridge F1 gate, live).
	out := captureStdout(t, func() {
		if err := CmdContext([]string{query, "--count", "3"}); err != nil {
			t.Errorf("CmdContext: %v", err)
		}
	})
	if !strings.Contains(out, seeded) {
		t.Fatalf("search-path run missing semantic-only seeded hit:\n%s", out)
	}
}
