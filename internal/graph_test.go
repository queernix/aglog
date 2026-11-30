package internal

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildGraph(t *testing.T) {
	agents := []Agent{parseAgent(map[string]any{"@id": "Agent/hermes", "name": "hermes"})}
	projects := []Project{parseProject(map[string]any{"@id": "Project/p1", "name": "p1"})}
	sessions := []Session{parseSession(map[string]any{"@id": "Session/s1", "agent": "Agent/hermes",
		"project": "Project/p1", "started_at": "2026-11-29T09:00:00Z"})}
	activities := []Activity{parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix",
		"summary": "s", "at": "2026-11-29T10:00:00Z", "session": "Session/s1",
		"mentions": []any{"Concept/c1"}})}
	concepts := []Concept{parseConcept(map[string]any{"@id": "Concept/c1", "label": "c1"})}
	g := BuildGraph(agents, projects, sessions, activities, nil, concepts, nil)
	if len(g.Nodes) != 5 {
		t.Fatalf("expected 5 nodes, got %d: %+v", len(g.Nodes), g.Nodes)
	}
	wantLinks := map[string]bool{
		"Session/s1|agent|Agent/hermes":   false,
		"Session/s1|project|Project/p1":   false,
		"Activity/a1|session|Session/s1":  false,
		"Activity/a1|mentions|Concept/c1": false,
	}
	for _, l := range g.Links {
		k := l.Source + "|" + l.Rel + "|" + l.Target
		if _, ok := wantLinks[k]; ok {
			wantLinks[k] = true
		}
	}
	for k, seen := range wantLinks {
		if !seen {
			t.Fatalf("missing link %s in %+v", k, g.Links)
		}
	}
	// empty graph must serialize as [] — never null (API contract, spec §3.1)
	b, err := json.Marshal(BuildGraph(nil, nil, nil, nil, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"nodes":[]`) || !strings.Contains(string(b), `"links":[]`) {
		t.Fatalf("empty graph JSON must be arrays, got: %s", b)
	}
}

// TestBuildGraphDiscoveredInDirection pins the discovered_in edge direction
// (spec §3.2: edge direction = triple direction — source is the subject,
// target the object; Knowledge is the subject of discovered_in).
func TestBuildGraphDiscoveredInDirection(t *testing.T) {
	knowledge := []Knowledge{parseKnowledge(map[string]any{"@id": "Knowledge/k1",
		"statement": "ElapsedRaw is seconds", "at": "2026-11-29T10:05:00Z",
		"discovered_in": "Activity/a1", "about": []any{}})}
	g := BuildGraph(nil, nil, nil, nil, knowledge, nil, nil)
	want := "Knowledge/k1|discovered_in|Activity/a1"
	for _, l := range g.Links {
		if l.Rel != "discovered_in" {
			continue
		}
		if got := l.Source + "|" + l.Rel + "|" + l.Target; got != want {
			t.Fatalf("discovered_in direction: got %s, want %s (source must be the subject)", got, want)
		}
		return
	}
	t.Fatalf("no discovered_in link emitted in %+v", g.Links)
}
