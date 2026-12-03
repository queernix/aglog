package internal

// Semantic clustering over the vector index (Desktop API GET /cluster —
// spec §3.2, plan Task 21 M2.5b): the server-side half of the client's
// "Semantic" grouping mode. For every embedded node (Activity, Knowledge,
// Concept and Project — the schema classes carrying @metadata.embedding;
// migration 003 widened the coverage from Activity/Knowledge to include
// the two prose types), the server queries the vector index for the node's
// k nearest neighbors in the same embedding space the context search
// uses, builds an undirected kNN graph, and clusters are its connected
// components.
//
// Determinism is a first-class contract (fixture regens must be
// byte-stable): neighbor selection ranks by vector distance with ties
// broken by node id (lexical), the API is asked for every candidate so the
// selection never depends on the server's own tie ordering, cluster ids are
// C1, C2, … ordered by each cluster's smallest member id, and assignments
// serialize sorted by node id (Go map marshaling).

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"time"
)

// ClusterCounts summarizes the assignment map in one place.
type ClusterCounts struct {
	Nodes    int `json:"nodes"`
	Clusters int `json:"clusters"`
}

// ClusterJSON is the /cluster wire DTO (Desktop API /cluster, spec §3.2).
type ClusterJSON struct {
	Assignments map[string]string `json:"assignments"`
	K           int               `json:"k"`
	GeneratedAt string            `json:"generated_at"`
	Counts      ClusterCounts     `json:"counts"`
}

// k bounds (spec §3.2 parameter table): the default neighbor count and the
// clamp ceiling.
const (
	clusterKDefault = 5
	clusterKMax     = 100
)

// clusterNeighbor is one vector-index hit: a candidate node id and its
// distance from the queried node's own embedding (lower = nearer; the
// values are comparable only within one node's hit list).
type clusterNeighbor struct {
	ID       string
	Distance float64
}

// clusterK parses ?k per the spec §3.2 coercion: omitted/empty → default;
// non-integer or <1 → default (treated as unset — the API coerces numeric
// parameters rather than rejecting them, the days precedent); >clusterKMax
// clamps. The effective value is echoed in the response.
func clusterK(r *http.Request) int {
	raw := r.URL.Query().Get("k")
	if raw == "" {
		return clusterKDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return clusterKDefault
	}
	return min(n, clusterKMax)
}

// BuildClusterAssignments is the deterministic clustering core (pure — the
// fixtures and the tests drive it with controlled hit lists).
//
// nodes is the assignment universe (every /graph node id); hits carries,
// per embedded node, the vector-index results for its own rendered text
// (the node itself may and usually does appear at distance ~0). For each
// embedded node the top-k neighbors are selected by distance with ties
// broken by id (ascending), self dropped; each selection is an undirected
// edge, and clusters are the connected components. Every node outside a
// component — the four non-embedded types (Actor, Session, Artifact,
// Repository: deliberately unembedded, migration 003's accepted coverage
// analysis), plus embedded docs with no hits (index catch-up lag) — forms
// its own singleton cluster. Cluster ids C1, C2, … are assigned with
// components ordered by their smallest member id, so the output depends
// only on the input SETS, never their order.
func BuildClusterAssignments(nodes []string, hits map[string][]clusterNeighbor, k int) (map[string]string, int) {
	// Union-find over the universe. Only edges whose both endpoints are in
	// the universe are used — a hit for a node the graph doesn't carry
	// (stale index) cannot be assigned a cluster.
	inUniverse := make(map[string]bool, len(nodes))
	parent := make(map[string]string, len(nodes))
	for _, id := range nodes {
		inUniverse[id] = true
		parent[id] = id
	}
	var find func(string) string
	find = func(x string) string {
		if parent[x] != x {
			parent[x] = find(parent[x])
		}
		return parent[x]
	}
	union := func(a, b string) {
		if ra, rb := find(a), find(b); ra != rb {
			parent[ra] = rb
		}
	}

	// Embedded ids in id order: deterministic iteration.
	ids := make([]string, 0, len(hits))
	for id := range hits {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		if !inUniverse[id] {
			continue
		}
		cands := append([]clusterNeighbor(nil), hits[id]...)
		sort.Slice(cands, func(i, j int) bool {
			if cands[i].Distance != cands[j].Distance {
				return cands[i].Distance < cands[j].Distance
			}
			return cands[i].ID < cands[j].ID // stable tie-break (spec determinism)
		})
		n := 0
		for _, c := range cands {
			if c.ID == id || !inUniverse[c.ID] {
				continue // self-drop; out-of-universe hits can't be assigned
			}
			if n == k {
				break
			}
			union(id, c.ID)
			n++
		}
	}

	// Components → members; every universe node lands in exactly one (a
	// node no edge touched is its own root — the singleton rule).
	comps := make(map[string][]string, len(nodes))
	for _, id := range nodes {
		comps[find(id)] = append(comps[find(id)], id)
	}

	// Clusters ordered by smallest member id (members sorted), ids C1, C2, …
	ordered := make([][]string, 0, len(comps))
	for _, members := range comps {
		sort.Strings(members)
		ordered = append(ordered, members)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i][0] < ordered[j][0] })
	assignments := make(map[string]string, len(nodes))
	for ci, members := range ordered {
		cid := fmt.Sprintf("C%d", ci+1)
		for _, m := range members {
			assignments[m] = cid
		}
	}
	return assignments, len(ordered)
}

// FetchClusters computes GET /cluster against the live database: the node
// universe from /graph (every node id gets an assignment), the embedded set
// from the four prose-class lists (Activity, Knowledge, Concept, Project —
// the schema's @metadata.embedding coverage, migration 003), and the
// neighbor graph from the STORED embedding vectors fetched in bulk (four
// plugin calls) with cosine distances computed locally — O(n²) over
// 768-float vectors, milliseconds at desktop scale.
//
// Equivalence with the per-node search path this replaced is pinned live
// (TestClusterBulkVectorEquivalenceLive): /api/search's vector mode reports
// distance (1-cos)/2 — exactly half the cosine distance between the stored
// vectors — a strictly monotone transform, so neighbor rankings, id
// tie-breaks and assignments are identical on any corpus. The bulk path
// exists because the search path re-embeds every query text and each search
// cost a measured ~0.55s against the live database (~54s for the ~99
// embedded docs, which also sailed past the serve WriteTimeout and reset
// the connection). Any fetch failure is a hard error: clustering IS the
// vector index, there is no term path to fall back to.
func FetchClusters(c *Client, k int, now time.Time) (ClusterJSON, error) {
	g, err := FetchGraph(c, GraphOptions{})
	if err != nil {
		return ClusterJSON{}, err
	}
	activities, err := c.Activities()
	if err != nil {
		return ClusterJSON{}, err
	}
	knowledge, err := c.KnowledgeDocs()
	if err != nil {
		return ClusterJSON{}, err
	}
	concepts, err := c.Concepts()
	if err != nil {
		return ClusterJSON{}, err
	}
	projects, err := c.Projects()
	if err != nil {
		return ClusterJSON{}, err
	}
	ids := make([]string, 0, len(activities)+len(knowledge)+len(concepts)+len(projects))
	for _, a := range activities {
		ids = append(ids, a.ID())
	}
	for _, kn := range knowledge {
		ids = append(ids, kn.ID())
	}
	for _, cp := range concepts {
		ids = append(ids, cp.ID())
	}
	for _, p := range projects {
		ids = append(ids, p.ID())
	}
	sort.Strings(ids) // deterministic pass order

	// The stored vectors — the same embeddings the index serves searches
	// from — fetched in four bulk calls instead of one embed-backed search
	// per node. Vectors for docs outside the embedded set are ignored by
	// construction (hits are only built between `ids` members).
	vecs := map[string][]float64{}
	if len(ids) > 0 {
		for _, typ := range []string{"Activity", "Knowledge", "Concept", "Project"} {
			v, err := c.Embeddings(typ)
			if err != nil {
				return ClusterJSON{}, err
			}
			for id, e := range v {
				vecs[id] = e
			}
		}
	}

	// L2-normalize once; a zero-norm or absent vector means the doc is not
	// in the index (async catch-up) — it clusters singly. Mismatched
	// dimensions (model/reindex skew) make a pair incomparable: skip the
	// edge rather than compute garbage.
	unit := make(map[string][]float64, len(ids))
	for _, id := range ids {
		v := vecs[id]
		if len(v) == 0 {
			continue
		}
		s := 0.0
		for _, x := range v {
			s += x * x
		}
		s = math.Sqrt(s)
		if s == 0 {
			continue
		}
		u := make([]float64, len(v))
		for i, x := range v {
			u[i] = x / s
		}
		unit[id] = u
	}

	// All-pairs cosine distance (1-cos), self excluded. Values may carry
	// float noise around 0 for near-identical texts; rankings — the only
	// thing the clustering core consumes — are unaffected.
	hits := make(map[string][]clusterNeighbor, len(unit))
	for _, id := range ids {
		if unit[id] == nil {
			continue
		}
		for _, oid := range ids {
			if oid == id || unit[oid] == nil || len(unit[id]) != len(unit[oid]) {
				continue
			}
			dot := 0.0
			for i := range unit[id] {
				dot += unit[id][i] * unit[oid][i]
			}
			hits[id] = append(hits[id], clusterNeighbor{ID: oid, Distance: 1 - dot})
		}
	}

	nodeIDs := make([]string, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodeIDs = append(nodeIDs, n.ID)
	}
	assignments, clusters := BuildClusterAssignments(nodeIDs, hits, k)
	return ClusterJSON{
		Assignments: assignments,
		K:           k,
		GeneratedAt: now.Format(time.RFC3339),
		Counts:      ClusterCounts{Nodes: len(assignments), Clusters: clusters},
	}, nil
}
