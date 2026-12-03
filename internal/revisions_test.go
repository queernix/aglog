package internal

// M2.12 server half (plan Task 21 Step 2f): revision-aware reads.
//
// /meta gains `revision` (the TerminusDB head commit id); GET /revisions
// lists recent commits newest-first; the document-backed read endpoints
// gain an optional `ref=<commit-id>` pinning reads to that commit
// (verified live on 12.1.0-rc3: the document API's `?ref=` query
// parameter is SILENTLY IGNORED — the versioned-read capability is the
// path form /api/document/{account}/{db}/local/commit/{id}, which works
// for ?id= and ?type= reads, and /api/woql/{...}/local/commit/{id});
// /cluster is live-only (the vector index has no historical state) and
// rejects `ref` loudly with 400 bad_request.
//
// These tests run against the live rc3 via setupCmdDB (the repo's live
// pattern): throwaway DBs, skip when the server is unreachable.

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// revisionsSetup boots a served API over a fresh throwaway DB and seeds
// ONE committed activity (state "one"); the ref-pinning tests commit a
// second state afterwards and pin back to the first.
func revisionsSetup(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Revision Test"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "implement", "--summary", "state one: seeded the corpus", "--mentions", "terminusdb"}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(BuildMux(NewClient(LoadConfig()), ""))
	t.Cleanup(ts.Close)
	code, body := httpBody(t, ts.URL+"/api/v1/meta")
	if code != 200 {
		t.Fatalf("meta: %d %s", code, body)
	}
	var meta struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal([]byte(body), &meta); err != nil {
		t.Fatalf("meta decode: %v", err)
	}
	return ts, meta.Revision
}

// TestMetaRevisionFieldLive pins the /meta revision contract: present,
// non-empty, equal to the /api/log head commit, and CHANGED by a commit.
func TestMetaRevisionFieldLive(t *testing.T) {
	ts, rev1 := revisionsSetup(t)
	if rev1 == "" {
		t.Fatal("/meta must carry a non-empty revision (the head commit id)")
	}
	// The pinned value must be the actual head of the commit log.
	c := NewClient(LoadConfig())
	head, err := c.Log(1)
	if err != nil || len(head) != 1 {
		t.Fatalf("log head: %v %v", head, err)
	}
	if rev1 != head[0].ID {
		t.Fatalf("meta revision %q != log head %q", rev1, head[0].ID)
	}
	// A new commit must move the revision.
	if err := CmdLog([]string{"--kind", "verify", "--summary", "state two: revision must move"}); err != nil {
		t.Fatal(err)
	}
	code, body := httpBody(t, ts.URL+"/api/v1/meta")
	if code != 200 {
		t.Fatalf("meta: %d %s", code, body)
	}
	var meta struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal([]byte(body), &meta); err != nil {
		t.Fatalf("meta decode: %v", err)
	}
	if meta.Revision == "" || meta.Revision == rev1 {
		t.Fatalf("revision must change after a commit: before %q after %q", rev1, meta.Revision)
	}
}

// TestRevisionsEndpointLive pins GET /api/v1/revisions: newest-first
// commit list, entry shape, head == /meta revision, and the limit
// coercion (bad/missing → default, hard cap, explicit values honored).
func TestRevisionsEndpointLive(t *testing.T) {
	ts, revHead := revisionsSetup(t)

	code, body := httpBody(t, ts.URL+"/api/v1/revisions")
	if code != 200 {
		t.Fatalf("revisions: %d %s", code, body)
	}
	var revs []RevisionJSON
	if err := json.Unmarshal([]byte(body), &revs); err != nil {
		t.Fatalf("revisions decode: %v", err)
	}
	if len(revs) == 0 {
		t.Fatal("revisions must list the seeded commits")
	}
	if revs[0].ID != revHead {
		t.Fatalf("revisions[0] %q must be the head == /meta revision %q", revs[0].ID, revHead)
	}
	// Every entry carries the full wire shape with a valid RFC3339 timestamp.
	for i, r := range revs {
		if r.ID == "" || r.Author == "" || r.Message == "" {
			t.Fatalf("entry %d missing fields: %+v", i, r)
		}
		if _, err := time.Parse(time.RFC3339, r.Timestamp); err != nil {
			t.Fatalf("entry %d timestamp %q not RFC3339: %v", i, r.Timestamp, err)
		}
	}
	// Newest-first: strictly non-increasing timestamps.
	for i := 1; i < len(revs); i++ {
		if revs[i-1].Timestamp < revs[i].Timestamp {
			t.Fatalf("revisions must be newest-first: %q before %q", revs[i-1].Timestamp, revs[i].Timestamp)
		}
	}
	// The default list covers the whole seeded history (init + schema +
	// session + log commits — more than a handful).
	c := NewClient(LoadConfig())
	all, err := c.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != len(all) {
		t.Fatalf("default limit must return the full history: got %d want %d", len(revs), len(all))
	}
	// limit=1 → exactly one entry.
	code, body = httpBody(t, ts.URL+"/api/v1/revisions?limit=1")
	if code != 200 {
		t.Fatalf("revisions limit=1: %d %s", code, body)
	}
	if err := json.Unmarshal([]byte(body), &revs); err != nil {
		t.Fatalf("revisions limit=1 decode: %v", err)
	}
	if len(revs) != 1 || revs[0].ID != revHead {
		t.Fatalf("limit=1 must return exactly the head: %+v", revs)
	}
	// bad limits coerce to the default, never error.
	for _, bad := range []string{"abc", "-3", "0", ""} {
		url := ts.URL + "/api/v1/revisions"
		if bad != "" {
			url += "?limit=" + bad
		}
		code, body = httpBody(t, url)
		if code != 200 {
			t.Fatalf("revisions limit=%q must coerce: %d %s", bad, code, body)
		}
		if err := json.Unmarshal([]byte(body), &revs); err != nil || len(revs) != len(all) {
			t.Fatalf("revisions limit=%q must return the default list", bad)
		}
	}
	// limit beyond the hard cap must not error (clamped server-side).
	code, _ = httpBody(t, ts.URL+"/api/v1/revisions?limit=99999")
	if code != 200 {
		t.Fatalf("revisions limit=99999 must clamp, not error: %d", code)
	}
	// bearer-gated (spec §3.1): the endpoint sits behind the auth wrapper.
	tsAuth := httptest.NewServer(BuildMux(NewClient(LoadConfig()), "sekrit"))
	defer tsAuth.Close()
	if code, _ := httpBody(t, tsAuth.URL+"/api/v1/revisions"); code != 401 {
		t.Fatalf("revisions must be bearer-gated: %d", code)
	}
}

// TestRefPinnedGraphReadLive pins the historical-read contract: after a
// second commit, /graph?ref=<first> returns the FIRST state while head
// returns the second; an unknown ref answers 404 not_found.
func TestRefPinnedGraphReadLive(t *testing.T) {
	ts, rev1 := revisionsSetup(t)
	// Second state: another activity, committed after rev1.
	if err := CmdLog([]string{"--kind", "decide", "--summary", "state two: pinned reads must see history"}); err != nil {
		t.Fatal(err)
	}

	// Head: both states visible.
	code, body := httpBody(t, ts.URL+"/api/v1/graph")
	if code != 200 || !strings.Contains(body, "state one") || !strings.Contains(body, "state two") {
		t.Fatalf("head graph must show both states: %d %s", code, truncate(body, 200))
	}
	// Pinned to rev1: ONLY the first state.
	code, body = httpBody(t, ts.URL+"/api/v1/graph?ref="+rev1)
	if code != 200 {
		t.Fatalf("graph?ref: %d %s", code, body)
	}
	if !strings.Contains(body, "state one") {
		t.Fatal("pinned graph must contain the first state")
	}
	if strings.Contains(body, "state two") {
		t.Fatal("pinned graph must NOT contain the second state")
	}
	// Unknown ref → 404 not_found envelope (spec: unknown ref → 404).
	code, body = httpBody(t, ts.URL+"/api/v1/graph?ref=deadbeefdeadbeefdeadbeefdeadbeef")
	if code != 404 || !strings.Contains(body, `"code": "not_found"`) {
		t.Fatalf("graph?ref=bogus must 404: %d %s", code, body)
	}
}

// TestRefPinnedReadEndpointsLive pins ref support across the remaining
// document-backed endpoints (/doc, /projects, /timeline, /workstream,
// /review) and the /cluster live-only rejection.
func TestRefPinnedReadEndpointsLive(t *testing.T) {
	ts, rev1 := revisionsSetup(t)
	// Second state: a new activity + concept, committed after rev1.
	if err := CmdLog([]string{"--kind", "implement", "--summary", "state two: more history",
		"--mentions", "revision-concept"}); err != nil {
		t.Fatal(err)
	}

	// /doc: a document created AFTER rev1 must be absent at rev1.
	c := NewClient(LoadConfig())
	conceptID, err := EnsureConcept(c, "revision-concept")
	if err != nil {
		t.Fatal(err)
	}
	code, body := httpBody(t, ts.URL+"/api/v1/doc?id="+conceptID)
	if code != 200 {
		t.Fatalf("doc at head must exist: %d %s", code, body)
	}
	code, body = httpBody(t, ts.URL+"/api/v1/doc?id="+conceptID+"&ref="+rev1)
	if code != 404 || !strings.Contains(body, `"code": "not_found"`) {
		t.Fatalf("doc?ref=<pre-creation> must 404: %d %s", code, body)
	}
	// A pre-existing document reads fine at rev1 (and identically to head).
	code, body = httpBody(t, ts.URL+"/api/v1/doc?id=Concept/terminusdb&ref="+rev1)
	if code != 200 || !strings.Contains(body, `"label": "terminusdb"`) {
		t.Fatalf("doc?ref on a pre-existing doc: %d %s", code, body)
	}

	// /projects: pinned read answers 200 with the same project list.
	code, body = httpBody(t, ts.URL+"/api/v1/projects?ref="+rev1)
	if code != 200 || !strings.Contains(body, "Revision Test") {
		t.Fatalf("projects?ref: %d %s", code, body)
	}

	// /timeline: the commit-2 activity must be absent at rev1.
	code, body = httpBody(t, ts.URL+"/api/v1/timeline?project=Project/revision-test&ref="+rev1)
	if code != 200 || !strings.Contains(body, "state one") || strings.Contains(body, "state two: more history") {
		t.Fatalf("timeline?ref must show the FIRST state: %d %s", code, truncate(body, 200))
	}
	// /workstream: same pinning, markdown form.
	code, body = httpBody(t, ts.URL+"/api/v1/workstream?project=Project/revision-test&ref="+rev1)
	if code != 200 || !strings.Contains(body, "state one") || strings.Contains(body, "state two: more history") {
		t.Fatalf("workstream?ref must show the FIRST state: %d %s", code, truncate(body, 200))
	}

	// /review: pinned read answers 200 (findings computed at that commit).
	code, body = httpBody(t, ts.URL+"/api/v1/review?ref="+rev1)
	if code != 200 || !strings.Contains(body, `"findings"`) {
		t.Fatalf("review?ref: %d %s", code, body)
	}

	// /cluster is LIVE-ONLY (the vector index has no historical state):
	// ref must be rejected loudly with 400 bad_request, never silently head.
	code, body = httpBody(t, ts.URL+"/api/v1/cluster?k=2&ref="+rev1)
	if code != 400 || !strings.Contains(body, `"code": "bad_request"`) || !strings.Contains(body, "live") {
		t.Fatalf("cluster?ref must 400 with a clear live-only message: %d %s", code, body)
	}

	// Unknown ref → 404 on every ref-capable endpoint.
	for _, ep := range []string{
		"/api/v1/doc?id=Concept/terminusdb",
		"/api/v1/projects",
		"/api/v1/timeline?project=Project/revision-test",
		"/api/v1/workstream?project=Project/revision-test",
		"/api/v1/review",
	} {
		sep := "?"
		if strings.Contains(ep, "?") {
			sep = "&"
		}
		code, body = httpBody(t, ts.URL+ep+sep+"ref=deadbeefdeadbeefdeadbeefdeadbeef")
		if code != 404 || !strings.Contains(body, `"code": "not_found"`) {
			t.Fatalf("%s?ref=bogus must 404: %d %s", ep, code, body)
		}
	}
}

// TestRevisionsLimitCoercion pins the ?limit coercion table (pure — no
// server): missing/empty → default 50; non-integer or <1 → default;
// >500 clamps to 500. The k-precedent semantics.
func TestRevisionsLimitCoercion(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", 50},
		{"abc", 50},
		{"0", 50},
		{"-3", 50},
		{"1", 1},
		{"50", 50},
		{"500", 500},
		{"501", 500},
		{"99999", 500},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "/api/v1/revisions", nil)
		if tc.raw != "" {
			r.URL.RawQuery = "limit=" + tc.raw
		}
		if got := revisionsLimit(r); got != tc.want {
			t.Errorf("limit=%q: got %d want %d", tc.raw, got, tc.want)
		}
	}
}

// TestBuildRevisions pins the pure revisions builder: newest-first
// (timestamp desc, stable), limit applied after ordering, RFC3339Nano
// UTC timestamps.
func TestBuildRevisions(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	mk := func(sec float64, id, msg string) Commit {
		return Commit{ID: id, Timestamp: float64(t0.Unix()) + sec, Author: "aglog", Message: msg}
	}
	commits := []Commit{
		mk(0, "c1", "first"),
		mk(120, "c3", "third"),
		mk(60, "c2", "second"),
		// Same timestamp as c3: stable sort keeps the input order (log order).
		mk(120, "c3b", "third-again"),
	}
	revs := buildRevisions(commits, 0)
	if len(revs) != 4 {
		t.Fatalf("limit=0 means no cap: got %d", len(revs))
	}
	wantOrder := []string{"c3", "c3b", "c2", "c1"} // c3 before c3b: stable
	for i, want := range wantOrder {
		if revs[i].ID != want {
			t.Fatalf("order[%d]: got %s want %s (%+v)", i, revs[i].ID, want, revs)
		}
	}
	if revs[0].Timestamp != t0.Add(120*time.Second).UTC().Format(time.RFC3339Nano) {
		t.Fatalf("timestamp not RFC3339Nano UTC: %q", revs[0].Timestamp)
	}
	revs = buildRevisions(commits, 2)
	if len(revs) != 2 || revs[0].ID != "c3" || revs[1].ID != "c3b" {
		t.Fatalf("limit=2: %+v", revs)
	}
}

// TestRevisionsFixtureShape documents the pinned fixture values the
// drift guard protects (meta.json revision == revisions.json head).
func TestRevisionsFixtureShape(t *testing.T) {
	revs := fixtureRevisions()
	if len(revs) == 0 {
		t.Fatal("fixtureRevisions must pin a non-empty history")
	}
	if fixtureRevision != revs[0].ID {
		t.Fatalf("meta fixture revision %q must equal revisions fixture head %q",
			fixtureRevision, revs[0].ID)
	}
}
