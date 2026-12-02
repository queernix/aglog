package internal

// Tests for GET /api/v1/cluster (Desktop API semantic clustering, plan
// Task 21 M2.5b): the deterministic clustering core over the §3.3 fixture
// corpus with stubbed vector hits (fixtures are in-memory, no network), the
// k coercion contract, and the live endpoint on a throwaway database.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// TestClusterKBounds pins the ?k coercion (spec §3.2 parameter table):
// omitted → 5, valid values honored, >100 clamped to 100, and every bad
// value (non-integer, <1) falls back to the default — the API coerces
// numeric parameters, it never rejects them (the days precedent).
func TestClusterKBounds(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"", "5"},       // omitted → default
		{"3", "3"},      // honored verbatim
		{"1", "1"},      // lower bound
		{"100", "100"},  // upper bound
		{"101", "100"},  // clamp
		{"1000", "100"}, // clamp
		{"abc", "5"},    // non-integer → default
		{"2.5", "5"},    // non-integer → default
		{"0", "5"},      // <1 → default
		{"-3", "5"},     // negative → default
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "/api/v1/cluster?k="+tc.raw, nil)
		if got := fmt.Sprint(clusterK(r)); got != tc.want {
			t.Errorf("clusterK(%q) = %s, want %s", tc.raw, got, tc.want)
		}
	}
}

// TestClusterFixtureCorpus pins the clustering core over the §3.3 fixture
// corpus with the stubbed vector hits cluster.json commits: k=2 splits the
// embedded set into its two subject groups ({a1,k1,k2} sacct/parser-elapsed,
// {a2,a3,a4} csv-export workstream) and leaves every non-embedded node a
// singleton, with clusters ordered by smallest member id.
func TestClusterFixtureCorpus(t *testing.T) {
	g := fixtureCorpusGraph(t)
	nodeIDs := make([]string, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodeIDs = append(nodeIDs, n.ID)
	}
	assignments, clusters := BuildClusterAssignments(nodeIDs, clusterFixtureVectorHits(), 2)
	want := map[string]string{
		"Activity/a1":         "C1", // sacct/parser + elapsed-semantics group
		"Knowledge/k1":        "C1",
		"Knowledge/k2":        "C1",
		"Activity/a2":         "C2", // csv-export workstream (a3's acceptance
		"Activity/a3":         "C2", // smoke covered that work)
		"Activity/a4":         "C2",
		"Actor/hermes":        "C3",
		"Actor/jamie":         "C4",
		"Artifact/report-csv": "C5",
		"Concept/sacct":       "C6",
		"Project/xdmod":       "C7",
		"Repository/aglog":    "C8",
		"Session/s1":          "C9",
		"Session/s2":          "C10",
	}
	const wantClusters = 10
	if clusters != wantClusters {
		t.Fatalf("clusters = %d, want %d (assignments %v)", clusters, wantClusters, assignments)
	}
	if len(assignments) != len(want) {
		t.Fatalf("assignments = %v, want %d entries", assignments, len(want))
	}
	for id, cid := range want {
		if assignments[id] != cid {
			t.Errorf("assignments[%s] = %q, want %q", id, assignments[id], cid)
		}
	}
}

// TestClusterDeterminism pins the M2.5b determinism contract: identical
// inputs serialize byte-identically, and neither hit-list order nor node
// order may leak into the output — only the (distance, id) ranking, the
// smallest-member cluster ordering, and Go's sorted-key map serialization
// may decide the bytes.
func TestClusterDeterminism(t *testing.T) {
	g := fixtureCorpusGraph(t)
	nodeIDs := make([]string, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodeIDs = append(nodeIDs, n.ID)
	}

	a1, c1 := BuildClusterAssignments(nodeIDs, clusterFixtureVectorHits(), 2)
	a2, c2 := BuildClusterAssignments(nodeIDs, clusterFixtureVectorHits(), 2)
	j1, err := json.Marshal(a1)
	if err != nil {
		t.Fatal(err)
	}
	j2, err := json.Marshal(a2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(j1, j2) || c1 != c2 {
		t.Fatalf("two identical calls differ:\n%s\n%s (%d vs %d clusters)", j1, j2, c1, c2)
	}

	// Reversed input orders (hits and nodes) must produce identical bytes.
	shuffled := map[string][]clusterNeighbor{}
	for id, hs := range clusterFixtureVectorHits() {
		rev := make([]clusterNeighbor, len(hs))
		for i, h := range hs {
			rev[len(hs)-1-i] = h
		}
		shuffled[id] = rev
	}
	revNodes := make([]string, len(nodeIDs))
	for i, n := range nodeIDs {
		revNodes[len(nodeIDs)-1-i] = n
	}
	a3, c3 := BuildClusterAssignments(revNodes, shuffled, 2)
	j3, err := json.Marshal(a3)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(j1, j3) || c3 != c1 {
		t.Fatalf("input order leaked into the output:\n%s\n%s (%d vs %d clusters)", j1, j3, c1, c3)
	}
}

// TestClusterTieBreak pins the stable tie-break on the selection boundary:
// with k=1 and two equally-distant candidates, the lexically smaller node
// id wins — regardless of the order the hits arrived in. This is the rule
// that makes fixture regeneration byte-stable when the vectorizer reports
// equal distances.
func TestClusterTieBreak(t *testing.T) {
	nodes := []string{"Activity/x-b", "Activity/x-c", "Activity/x-a", "Concept/zz"}
	hits := map[string][]clusterNeighbor{
		"Activity/x-a": {
			{"Activity/x-c", 0.5}, {"Activity/x-b", 0.5}, {"Activity/x-a", 0.0},
		},
	}
	assignments, clusters := BuildClusterAssignments(nodes, hits, 1)
	want := map[string]string{
		"Activity/x-a": "C1", "Activity/x-b": "C1", // tied at 0.5 → id order picks x-b
		"Activity/x-c": "C2", // the tied loser stays outside the component
		"Concept/zz":   "C3",
	}
	if clusters != 3 || len(assignments) != 4 {
		t.Fatalf("clusters=%d assignments=%v", clusters, assignments)
	}
	for id, cid := range want {
		if assignments[id] != cid {
			t.Errorf("assignments[%s] = %q, want %q", id, assignments[id], cid)
		}
	}
	// The same input with the tied hits swapped must not change anything.
	hits["Activity/x-a"] = []clusterNeighbor{
		{"Activity/x-b", 0.5}, {"Activity/x-c", 0.5}, {"Activity/x-a", 0.0},
	}
	assignments2, _ := BuildClusterAssignments(nodes, hits, 1)
	if fmt.Sprint(assignments2) != fmt.Sprint(assignments) {
		t.Fatalf("tie-break is input-order sensitive:\n%v\n%v", assignments, assignments2)
	}
}

// TestClusterSingletonsAndEmpty pins the universe rules: nodes without
// embeddings (or without hits — index catch-up lag) cluster singly, and an
// empty universe returns a non-nil empty map ({} on the wire, never null).
func TestClusterSingletonsAndEmpty(t *testing.T) {
	nodes := []string{"Project/p", "Actor/a", "Session/s"}
	assignments, clusters := BuildClusterAssignments(nodes, nil, 5)
	want := map[string]string{"Actor/a": "C1", "Project/p": "C2", "Session/s": "C3"}
	if clusters != 3 || fmt.Sprint(assignments) != fmt.Sprint(want) {
		t.Fatalf("non-embedded nodes must cluster singly in id order: %v (%d)", assignments, clusters)
	}

	// An embedded node whose search came back empty (index lag) is a
	// singleton like any other unembedded node.
	assignments, clusters = BuildClusterAssignments([]string{"Activity/a1", "Concept/c"},
		map[string][]clusterNeighbor{"Activity/a1": {}}, 5)
	want = map[string]string{"Activity/a1": "C1", "Concept/c": "C2"}
	if clusters != 2 || fmt.Sprint(assignments) != fmt.Sprint(want) {
		t.Fatalf("index-lagged node must be a singleton: %v (%d)", assignments, clusters)
	}

	// Empty database: {} with zero clusters, never nil (null on the wire).
	assignments, clusters = BuildClusterAssignments(nil, nil, 5)
	if assignments == nil || len(assignments) != 0 || clusters != 0 {
		t.Fatalf("empty universe must be {} with 0 clusters, got %v (%d)", assignments, clusters)
	}
}

// TestClusterEmbeddingText pins the template mirror: the search query for
// each embedded node is exactly the text the schema's @metadata.embedding
// template renders ("{{summary}}. {{detail}}" / "{{statement}}. {{detail}}"),
// so the query embeds to the document's own embedding.
func TestClusterEmbeddingText(t *testing.T) {
	a := parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix",
		"summary": "fixed parser regex", "detail": "anchored the pattern", "at": "2026-11-29T10:00:00Z"})
	if got := activityEmbeddingText(a); got != "fixed parser regex. anchored the pattern" {
		t.Fatalf("activityEmbeddingText = %q", got)
	}
	a2 := parseActivity(map[string]any{"@id": "Activity/a2", "kind": "implement",
		"summary": "built csv export", "at": "2026-11-29T11:00:00Z"})
	if got := activityEmbeddingText(a2); got != "built csv export. " {
		t.Fatalf("activityEmbeddingText without detail = %q", got)
	}
	k := parseKnowledge(map[string]any{"@id": "Knowledge/k1",
		"statement": "ElapsedRaw is seconds", "detail": "wall-clock, not cpu", "at": "2026-11-29T10:05:00Z"})
	if got := knowledgeEmbeddingText(k); got != "ElapsedRaw is seconds. wall-clock, not cpu" {
		t.Fatalf("knowledgeEmbeddingText = %q", got)
	}
}

// TestClusterServeLive exercises the endpoint end to end on a throwaway
// database: two clearly-distinct subject groups must form two semantic
// clusters at k=2, the assignment universe must equal the /graph node set,
// a second call must return identical assignments, and the k coercions
// must be echoed. Skips when the vector stack is unavailable (the
// TestContextSearchPathLive pattern).
func TestClusterServeLive(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Cluster Live"}); err != nil {
		t.Fatal(err)
	}
	pg := []string{
		"tuned postgresql autovacuum thresholds on the reports database",
		"rebalanced postgresql vacuum workers to cut table bloat",
		"documented postgresql vacuum tuning parameters for the ops runbook",
	}
	tsx := []string{
		"refactored the react dashboard components to typescript strict mode",
		"migrated react class components to typescript hooks",
		"added typescript generics to the react form widgets",
	}
	for _, s := range append(append([]string{}, pg...), tsx...) {
		if err := CmdLog([]string{"--kind", "implement", "--summary", s}); err != nil {
			t.Fatal(err)
		}
	}
	c := NewClient(LoadConfig())

	// Vector indexing is asynchronous (the context tests' index catch-up
	// window), and a doc becomes searchable BEFORE the full corpus is
	// consolidated: a freshly indexed doc's neighborhood then contains only
	// the partially indexed set, which can fabricate cross-group edges. The
	// gate must therefore be the FULL view: every seeded text must return
	// every seeded activity before the clustering assertions run.
	all := append(append([]string{}, pg...), tsx...)
	ready := 0
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) && ready < len(all) {
		ready = 0
		for _, s := range all {
			hits, err := c.Search(s, SearchVector, []string{"Activity"}, len(all)+1)
			if err != nil {
				t.Skipf("vector search unavailable on this stack (%v) — vector stack required", err)
			}
			if len(hits) >= len(all) {
				ready++
			}
		}
		if ready < len(all) {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if ready < len(all) {
		t.Fatal("vector index did not consolidate the seeded corpus after 60s (index catch-up)")
	}

	ts := httptest.NewServer(BuildMux(NewClient(LoadConfig()), ""))
	t.Cleanup(ts.Close)

	start := time.Now()
	code, body := httpBody(t, ts.URL+"/api/v1/cluster?k=2")
	elapsed := time.Since(start)
	if code != 200 {
		t.Fatalf("cluster: %d %s", code, body)
	}
	var resp ClusterJSON
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode cluster response: %v", err)
	}
	if resp.K != 2 {
		t.Fatalf("k echo: %d", resp.K)
	}

	// The assignment universe is exactly the /graph node set.
	code, gbody := httpBody(t, ts.URL+"/api/v1/graph")
	if code != 200 {
		t.Fatalf("graph: %d %s", code, gbody)
	}
	var g GraphJSON
	if err := json.Unmarshal([]byte(gbody), &g); err != nil {
		t.Fatalf("decode graph response: %v", err)
	}
	if len(g.Nodes) != len(resp.Assignments) {
		t.Fatalf("assignments cover %d nodes, /graph has %d", len(resp.Assignments), len(g.Nodes))
	}
	for _, n := range g.Nodes {
		if _, ok := resp.Assignments[n.ID]; !ok {
			t.Errorf("graph node %s has no cluster assignment", n.ID)
		}
	}
	distinct := map[string]bool{}
	for _, cid := range resp.Assignments {
		distinct[cid] = true
	}
	if resp.Counts.Nodes != len(resp.Assignments) || resp.Counts.Clusters != len(distinct) {
		t.Fatalf("counts inconsistent: %+v (%d assignments, %d distinct clusters)",
			resp.Counts, len(resp.Assignments), len(distinct))
	}

	// The two subject groups: each group shares one cluster id, and the
	// groups must not share it with each other.
	acts, err := c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	clusterOf := func(summary string) string {
		for _, a := range acts {
			if a.Summary() == summary {
				return resp.Assignments[a.ID()]
			}
		}
		t.Fatalf("seeded activity %q not found in the activity list", summary)
		return ""
	}
	for _, group := range [][]string{pg, tsx} {
		for i := 1; i < len(group); i++ {
			if clusterOf(group[i]) != clusterOf(group[0]) {
				t.Errorf("subject group split: %q → %s, %q → %s",
					group[i], clusterOf(group[i]), group[0], clusterOf(group[0]))
			}
		}
	}
	if clusterOf(pg[0]) == clusterOf(tsx[0]) {
		t.Errorf("the two subject groups share cluster %s — they must not merge", clusterOf(pg[0]))
	}

	// Determinism (M2.5b first-class requirement): a second call returns
	// identical assignments.
	_, body2 := httpBody(t, ts.URL+"/api/v1/cluster?k=2")
	var resp2 ClusterJSON
	if err := json.Unmarshal([]byte(body2), &resp2); err != nil {
		t.Fatalf("decode second cluster response: %v", err)
	}
	if fmt.Sprint(resp.Assignments) != fmt.Sprint(resp2.Assignments) {
		t.Fatalf("assignments not stable across calls:\n%v\n%v", resp.Assignments, resp2.Assignments)
	}

	// k coercions echo the effective value (spec §3.2).
	for _, tc := range []struct{ q, wantK string }{
		{"", `"k": 5`},          // omitted → default
		{"?k=abc", `"k": 5`},    // non-integer → default
		{"?k=0", `"k": 5`},      // <1 → default
		{"?k=1000", `"k": 100`}, // clamp
		{"?k=7", `"k": 7`},      // honored verbatim
	} {
		code, body := httpBody(t, ts.URL+"/api/v1/cluster"+tc.q)
		if code != 200 || !strings.Contains(body, tc.wantK) {
			t.Errorf("k coercion %q: %d %s", tc.q, code, body)
		}
	}

	// Bearer gate: the route is auth-wrapped like every other endpoint.
	tsAuth := httptest.NewServer(BuildMux(NewClient(LoadConfig()), "sekrit"))
	defer tsAuth.Close()
	if code, _ := httpBody(t, tsAuth.URL+"/api/v1/cluster"); code != 401 {
		t.Fatalf("cluster bearer gate: %d", code)
	}
	t.Logf("cluster over %d embedded docs: %s (first call, cold index)", len(all), elapsed)
}

// TestClusterEmptyDBLive pins the empty-database response: no graph nodes →
// assignments {} (never null), k default 5, counts all zero.
func TestClusterEmptyDBLive(t *testing.T) {
	setupCmdDB(t) // fresh init — zero graph nodes
	ts := httptest.NewServer(BuildMux(NewClient(LoadConfig()), ""))
	t.Cleanup(ts.Close)
	code, body := httpBody(t, ts.URL+"/api/v1/cluster")
	if code != 200 {
		t.Fatalf("cluster on empty DB: %d %s", code, body)
	}
	var resp ClusterJSON
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Assignments == nil || len(resp.Assignments) != 0 {
		t.Fatalf("empty DB must return {} assignments, got %v (nil would serialize as null)", resp.Assignments)
	}
	if resp.K != 5 || resp.Counts.Nodes != 0 || resp.Counts.Clusters != 0 {
		t.Fatalf("empty DB defaults/counts: %+v", resp)
	}
}

// TestClusterServerErrorPath pins the 500 server_error envelope when the
// database is unreachable (the TestServeServerErrorPath pattern).
func TestClusterServerErrorPath(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadURL := "http://" + l.Addr().String()
	l.Close()
	t.Setenv("AGLOG_URL", deadURL)
	ts := httptest.NewServer(BuildMux(NewClient(LoadConfig()), ""))
	t.Cleanup(ts.Close)
	code, body := httpBody(t, ts.URL+"/api/v1/cluster")
	if code != 500 || !strings.Contains(body, `"code": "server_error"`) {
		t.Fatalf("cluster server_error envelope: %d %s", code, body)
	}
}

// TestClusterPerfLive is the /cluster performance probe on a modest corpus
// (report-only, the perfsmoke pattern): 40 activities across four subject
// groups in a throwaway DB, one full clustering pass timed. Run:
//
//	AGLOG_CLUSTER_PERF=1 go test ./internal/ -run TestClusterPerfLive -count=1 -v
func TestClusterPerfLive(t *testing.T) {
	if os.Getenv("AGLOG_CLUSTER_PERF") == "" {
		t.Skip("set AGLOG_CLUSTER_PERF=1 to run the cluster perf probe (report only)")
	}
	c := testClient(t)
	if err := c.CreateDB("cluster perf", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	subjects := []string{
		"postgresql vacuum tuning",
		"react typescript refactor",
		"terminusdb woql indexing",
		"go concurrency profiling",
	}
	batch := []map[string]any{
		{"@type": "Actor", "@id": "Actor/perf", "name": "perf", "actor_type": "agent"},
		{"@type": "Session", "@id": "Session/perf", "actor": "Actor/perf",
			"project": "Project/cluster-perf", "started_at": base, "summary": "perf"},
		{"@type": "Project", "@id": "Project/cluster-perf", "name": "cluster-perf"},
	}
	for gi, subj := range subjects {
		for i := 0; i < 10; i++ {
			batch = append(batch, map[string]any{"@type": "Activity",
				"@id": fmt.Sprintf("Activity/g%d-i%02d", gi, i), "kind": "implement",
				"summary": fmt.Sprintf("%s step %d: %s work item %d", subj, i, subj, i),
				"at":      base, "session": "Session/perf",
				"mentions": []any{}, "produced": []any{}, "related_to": []any{},
				"actors": []any{"Actor/perf"}})
		}
	}
	if _, err := c.Post(batch, "cluster perf", "seed", false); err != nil {
		t.Fatal(err)
	}
	// Index catch-up (async embedding at commit): the gate is the FULL view
	// (see TestClusterServeLive — partial neighborhoods fabricate edges),
	// so poll until one seeded text sees every activity.
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		hits, err := c.Search(subjects[0]+" step 0", SearchVector, []string{"Activity"}, 45)
		if err == nil && len(hits) >= 40 {
			break
		}
		time.Sleep(time.Second)
	}
	// Two passes: the second exercises the warm path.
	for pass := 1; pass <= 2; pass++ {
		start := time.Now()
		resp, err := FetchClusters(c, 5, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("pass %d: cluster over %d nodes → %d clusters in %s",
			pass, resp.Counts.Nodes, resp.Counts.Clusters, time.Since(start))
	}
}
