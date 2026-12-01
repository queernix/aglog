package internal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testClient returns a client pointed at a throwaway test database.
// Skips when the local TerminusDB is not running.
func testClient(t *testing.T) *Client {
	t.Helper()
	c := NewClient(LoadConfig())
	if !c.Ping() {
		t.Skipf("TerminusDB not reachable at %s — start it: docker compose up -d", c.cfg.URL)
	}
	c.cfg.DB = fmt.Sprintf("aglog_test_%d", timeNowNanos())
	_ = c.DeleteDB() // ignore: may not exist
	t.Cleanup(func() { _ = c.DeleteDB() })
	return c
}

// timeNowNanos is collision-proof: the full UnixNano value makes two
// concurrent/sequential test clients sharing a DB name effectively
// impossible (the old UnixNano%1000 collided ~1 in 1000 runs).
func timeNowNanos() int64 { return time.Now().UnixNano() }

// TestTestClientsGetDistinctDBs pins the helper's collision-proof contract.
// (The old %1000 suffix made the underlying flake a 1-in-1000 event, so a
// failing RED was not reproducible — this test pins the fixed behavior.)
func TestTestClientsGetDistinctDBs(t *testing.T) {
	c1 := testClient(t)
	c2 := testClient(t)
	if c1.cfg.DB == c2.cfg.DB {
		t.Fatalf("two test clients collided on DB name %q", c1.cfg.DB)
	}
}

func TestClientDBLifecycle(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	ok, err := c.DBExists()
	if err != nil || !ok {
		t.Fatalf("DBExists=%v err=%v", ok, err)
	}
	if err := c.CreateDB("again", "idempotent"); err != nil {
		t.Fatalf("second CreateDB must be a no-op: %v", err)
	}
	if err := c.DeleteDB(); err != nil {
		t.Fatal(err)
	}
	ok, _ = c.DBExists()
	if ok {
		t.Fatal("db should be gone")
	}
}

func TestClientDocuments(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	// idempotent re-apply
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatalf("schema re-apply failed: %v", err)
	}
	classes, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	// The schema graph always contains one @context doc; count Class docs
	// against the Class docs in SchemaDocs (which also carries the @context).
	var n, want int
	for _, d := range classes {
		if typeOf(d) == "Class" {
			n++
		}
	}
	for _, d := range SchemaDocs() {
		if typeOf(d) == "Class" {
			want++
		}
	}
	if n != want {
		t.Fatalf("expected %d schema classes, got %d", want, n)
	}
	// the @context replacement (store_indices gate for automatic indexing)
	// must be live in the schema graph after ApplySchema.
	var ctx map[string]any
	for _, d := range classes {
		if typeOf(d) == "@context" {
			ctx = d
		}
	}
	if ctx == nil {
		t.Fatal("schema graph has no @context document")
	}
	meta, _ := ctx["@metadata"].(map[string]any)
	tdb, _ := meta["terminusdb"].(map[string]any)
	opts, _ := tdb["options"].([]any)
	found := false
	for _, o := range opts {
		if o == "store_indices" {
			found = true
		}
	}
	if !found {
		t.Fatalf("@context missing @metadata.terminusdb.options [\"store_indices\"]: %v", ctx)
	}

	// insert (supplied id) + list + getone
	ids, err := c.Post([]map[string]any{{"@type": "Actor", "@id": "Actor/hermes", "name": "hermes", "actor_type": "agent"}}, "tester", "unit insert", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "Actor/hermes" {
		t.Fatalf("unexpected ids: %v", ids)
	}
	docs, err := c.List("Actor")
	if err != nil || len(docs) != 1 || str(docs[0], "name") != "hermes" {
		t.Fatalf("list: %v %v", docs, err)
	}
	doc, found, err := c.GetOne("Actor/hermes")
	if err != nil || !found || str(doc, "name") != "hermes" {
		t.Fatalf("getone: %v %v %v", doc, found, err)
	}
	if _, found, _ := c.GetOne("Actor/missing"); found {
		t.Fatal("missing doc reported found")
	}

	// replace
	doc["description"] = "the local agent"
	if err := c.Replace(doc, "tester", "unit replace"); err != nil {
		t.Fatal(err)
	}
	doc2, _, _ := c.GetOne("Actor/hermes")
	if str(doc2, "description") != "the local agent" {
		t.Fatalf("replace did not stick: %v", doc2)
	}
}

// TestClientWoqlRequestShape pins the /api/woql wire contract with an
// httptest stub: POST /api/woql/{account}/{db}, body {"query": <AST>},
// basic auth, bindings decoded from the api:WoqlResponse envelope.
func TestClientWoqlRequestShape(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		if u, p, ok := r.BasicAuth(); !ok || u != "admin" || p != "root" {
			t.Errorf("basic auth missing/wrong: %q %q ok=%v", u, p, ok)
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &gotBody); err != nil {
			t.Errorf("request body not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"@type":"api:WoqlResponse","api:status":"api:success",
		 "api:variable_names":["D","Doc"],
		 "bindings":[{"D":"Actor/hermes","Doc":{"@id":"Actor/hermes","@type":"Actor","name":"hermes"}}],
		 "deletes":0,"inserts":0}`)
	}))
	defer ts.Close()
	c := NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
	query := map[string]any{"@type": "Triple",
		"subject":   map[string]any{"@type": "NodeValue", "variable": "D"},
		"predicate": map[string]any{"@type": "NodeValue", "node": "rdf:type"},
		"object":    map[string]any{"@type": "NodeValue", "node": "@schema:Agent"}}
	bindings, err := c.Woql(query)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != "/api/woql/admin/db1" {
		t.Fatalf("request: %s %s, want POST /api/woql/admin/db1", gotMethod, gotPath)
	}
	if !reflect.DeepEqual(gotBody["query"], query) {
		t.Fatalf("query AST not carried verbatim in the query field: %v", gotBody["query"])
	}
	if len(bindings) != 1 {
		t.Fatalf("expected 1 binding, got %d", len(bindings))
	}
	doc, ok := bindings[0]["Doc"].(map[string]any)
	if !ok || str(doc, "name") != "hermes" {
		t.Fatalf("Doc binding not decoded: %v", bindings[0])
	}
}

// TestClientWoqlHTTPError pins the error path: a non-2xx WOQL response must
// surface as an error carrying the status (fallbacks key off this).
func TestClientWoqlHTTPError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"api:message":"boom"}`, http.StatusInternalServerError)
	}))
	defer ts.Close()
	c := NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
	if _, err := c.Woql(map[string]any{"@type": "Triple"}); err == nil {
		t.Fatal("expected error on HTTP 500")
	} else if !strings.Contains(err.Error(), "500") {
		t.Fatalf("error must carry the status: %v", err)
	}
}

// TestClientWoqlAtPathShape pins the pinning plumbing wire contract with an
// httptest stub: WoqlAt posts to /api/woql/{account}/{db}/{ref} for BOTH ref
// forms — the branch form (local/branch/main) and the commit-addressed form
// (local/commit/<id>, the time-travel read path from the WOQL howto).
func TestClientWoqlAtPathShape(t *testing.T) {
	var gotPaths []string
	var gotBodies []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.Method+" "+r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("request body not JSON: %v", err)
		}
		gotBodies = append(gotBodies, body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"@type":"api:WoqlResponse","api:status":"api:success","bindings":[],"deletes":0,"inserts":0}`)
	}))
	defer ts.Close()
	c := NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
	query := map[string]any{"@type": "Triple",
		"subject":   map[string]any{"@type": "NodeValue", "variable": "D"},
		"predicate": map[string]any{"@type": "NodeValue", "node": "rdf:type"},
		"object":    map[string]any{"@type": "NodeValue", "node": "@schema:Agent"}}

	if _, err := c.WoqlAt(query, "local/branch/main"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.WoqlAt(query, "local/commit/9w8hk3y6rb8tjdy961ed3i536ntkqd8"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"POST /api/woql/admin/db1/local/branch/main",
		"POST /api/woql/admin/db1/local/commit/9w8hk3y6rb8tjdy961ed3i536ntkqd8",
	}
	if !reflect.DeepEqual(gotPaths, want) {
		t.Fatalf("paths: %v, want %v", gotPaths, want)
	}
	for _, body := range gotBodies {
		if !reflect.DeepEqual(body["query"], query) {
			t.Fatalf("query AST not carried verbatim in the query field: %v", body["query"])
		}
	}
	// the plain Woql path is unchanged by the refactor
	if _, err := c.Woql(query); err != nil {
		t.Fatal(err)
	}
	if gotPaths[len(gotPaths)-1] != "POST /api/woql/admin/db1" {
		t.Fatalf("plain Woql path changed: %v", gotPaths[len(gotPaths)-1])
	}
}

// TestClientSearchRequestShape pins the /api/search wire contract with an
// httptest stub: POST /api/search/{account}/{db}, JSON body {"q","mode",
// "count","doc_type"}, hits decoded (id percent-decoded, distance kept).
func TestClientSearchRequestShape(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &gotBody); err != nil {
			t.Errorf("request body not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `[{"id":"Knowledge/lesson%20one","distance":0.42},
		 {"id":"Activity/fix%20login","distance":0.7}]`)
	}))
	defer ts.Close()
	c := NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
	hits, err := c.Search("wise lesson", SearchHybrid, []string{"Knowledge", "Activity"}, 20)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != "/api/search/admin/db1" {
		t.Fatalf("request: %s %s, want POST /api/search/admin/db1", gotMethod, gotPath)
	}
	if gotBody["q"] != "wise lesson" || gotBody["mode"] != "hybrid" || gotBody["count"] != float64(20) {
		t.Fatalf("body params wrong: %v", gotBody)
	}
	types, ok := gotBody["doc_type"].([]any)
	if !ok || len(types) != 2 || types[0] != "Knowledge" || types[1] != "Activity" {
		t.Fatalf("doc_type wrong: %v", gotBody["doc_type"])
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d", len(hits))
	}
	if hits[0].ID != "Knowledge/lesson one" || hits[0].Distance != 0.42 {
		t.Fatalf("hit 0 not decoded/decoded id: %+v", hits[0])
	}
	if hits[1].ID != "Activity/fix login" {
		t.Fatalf("hit 1 id not percent-decoded: %+v", hits[1])
	}
}

// TestClientSearchHTTPError pins the error path that triggers the context
// fallback: any non-2xx from /api/search surfaces as an error.
func TestClientSearchHTTPError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"api:message":"search engine 500"}`, http.StatusInternalServerError)
	}))
	defer ts.Close()
	c := NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
	if _, err := c.Search("q", SearchHybrid, nil, 10); err == nil {
		t.Fatal("expected error on HTTP 500")
	}
}

// TestPostDuplicateErrorSentinel pins the duplicate-id contract the Ensure*
// create-race fix depends on (plan Task 18d): posting a document whose id
// already exists fails with an error matching ErrDuplicateDocument (the
// live shape, probed: HTTP 400, api:error @type api:DocumentIdAlreadyExists).
func TestPostDuplicateErrorSentinel(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{"@type": "Concept", "@id": "Concept/dup", "label": "dup"}
	if _, err := c.Post([]map[string]any{doc}, "tester", "first", false); err != nil {
		t.Fatal(err)
	}
	_, err := c.Post([]map[string]any{doc}, "tester", "second", false)
	if err == nil {
		t.Fatal("expected duplicate-id error, got nil")
	}
	if !errors.Is(err, ErrDuplicateDocument) {
		t.Fatalf("duplicate Post must match ErrDuplicateDocument: %v", err)
	}
	// A non-duplicate HTTP error must NOT match the sentinel.
	_, err = c.Post([]map[string]any{{"@type": "NoSuchClass", "@id": "X/1"}}, "tester", "bad type", false)
	if err == nil {
		t.Fatal("expected schema error, got nil")
	}
	if errors.Is(err, ErrDuplicateDocument) {
		t.Fatalf("schema error must not match ErrDuplicateDocument: %v", err)
	}
}

// TestWoqlUpdateRequestShape pins the WOQL update wire contract with an
// httptest stub: POST /api/woql/{account}/{db}, body {"query": <AST>,
// "commit_info": {author, message}} — the atomic link mutation transport.
func TestWoqlUpdateRequestShape(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &gotBody); err != nil {
			t.Errorf("request body not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"@type":"api:WoqlResponse","api:status":"api:success","bindings":[{}],"deletes":0,"inserts":1}`)
	}))
	defer ts.Close()
	c := NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
	query := map[string]any{"@type": "AddTriple",
		"subject":   woqlNodeConst("Activity/a1"),
		"predicate": woqlNodeConst("mentions"),
		"object":    woqlValueNode("Concept/c1")}
	if err := c.WoqlUpdate(query, "hermes", "link Activity/a1 mentions Concept/c1"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != "/api/woql/admin/db1" {
		t.Fatalf("request: %s %s, want POST /api/woql/admin/db1", gotMethod, gotPath)
	}
	if !reflect.DeepEqual(gotBody["query"], query) {
		t.Fatalf("query AST not carried verbatim: %v", gotBody["query"])
	}
	ci, ok := gotBody["commit_info"].(map[string]any)
	if !ok || ci["author"] != "hermes" || ci["message"] != "link Activity/a1 mentions Concept/c1" {
		t.Fatalf("commit_info wrong: %v", gotBody["commit_info"])
	}
}
