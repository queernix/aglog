package internal

// Semantic clustering over the vector index (Desktop API GET /cluster —
// spec §3.2, plan Task 21 M2.5b): the server-side half of the client's
// "Semantic" grouping mode. For every embedded node (Activity and Knowledge
// — the schema classes carrying @metadata.embedding), the server queries
// the vector index for the node's k nearest neighbors in the same embedding
// space the context search uses, builds an undirected kNN graph, and
// clusters are its connected components.
//
// Determinism is a first-class contract (fixture regens must be
// byte-stable): neighbor selection ranks by vector distance with ties
// broken by node id (lexical), the API is asked for every candidate so the
// selection never depends on the server's own tie ordering, cluster ids are
// C1, C2, … ordered by each cluster's smallest member id, and assignments
// serialize sorted by node id (Go map marshaling).

import (
	"fmt"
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

// activityEmbeddingText mirrors the Activity @metadata.embedding template
// (internal/schema.go: "{{summary}}. {{detail}}") — querying the index with
// the document's own rendered text embeds to the document's embedding, so
// the hit list is the node's true neighborhood.
func activityEmbeddingText(a Activity) string { return a.Summary() + ". " + a.Detail() }

// knowledgeEmbeddingText mirrors the Knowledge template
// ("{{statement}}. {{detail}}").
func knowledgeEmbeddingText(k Knowledge) string { return k.Statement() + ". " + k.Detail() }

// BuildClusterAssignments is the deterministic clustering core (pure — the
// fixtures and the tests drive it with controlled hit lists).
//
// nodes is the assignment universe (every /graph node id); hits carries,
// per embedded node, the vector-index results for its own rendered text
// (the node itself may and usually does appear at distance ~0). For each
// embedded node the top-k neighbors are selected by distance with ties
// broken by id (ascending), self dropped; each selection is an undirected
// edge, and clusters are the connected components. Every node outside a
// component — the six non-embedded types, plus embedded docs with no hits
// (index catch-up lag) — forms its own singleton cluster. Cluster ids
// C1, C2, … are assigned with components ordered by their smallest member
// id, so the output depends only on the input SETS, never their order.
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
// from the Activity/Knowledge lists, one vector search per embedded node
// (its own rendered text as the query — the same /api/search machinery the
// context command's search path uses), then the deterministic core. Any
// search failure is a hard error: clustering IS the vector index, there is
// no term path to fall back to.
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
	texts := map[string]string{}
	for _, a := range activities {
		texts[a.ID()] = activityEmbeddingText(a)
	}
	for _, kn := range knowledge {
		texts[kn.ID()] = knowledgeEmbeddingText(kn)
	}
	ids := make([]string, 0, len(texts))
	for id := range texts {
		ids = append(ids, id)
	}
	sort.Strings(ids) // deterministic search order

	hits := map[string][]clusterNeighbor{}
	if len(ids) > 0 {
		// Ask for every embedded node + self: neighbor selection happens
		// client-side with the stable (distance, id) ranking, so the result
		// cannot depend on the search API's own tie ordering or truncation.
		count := len(ids) + 1
		for _, id := range ids {
			sh, err := c.Search(texts[id], SearchVector, []string{"Activity", "Knowledge"}, count)
			if err != nil {
				return ClusterJSON{}, err
			}
			for _, h := range sh {
				hits[id] = append(hits[id], clusterNeighbor{ID: h.ID, Distance: h.Distance})
			}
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
