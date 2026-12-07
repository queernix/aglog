package internal

// Performance smoke for the WOQL-backed fetch paths (Task 18c item 5).
// Report-only, no gate: opt in with AGLOG_PERF_SMOKE=1 against the live
// TerminusDB. Seeds ~5.4k documents into a throwaway database (created and
// dropped by testClient), then times the new WOQL fetches and, for
// comparison, the old list-then-filter strategy reimplemented inline from
// the pre-migration code (Agents()/Projects()/... + client-side filters).

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// seedPerfDB inserts the document population: 5 projects × 120 sessions ×
// 7 activities, 1 knowledge per activity — 5,406 documents in all.
func seedPerfDB(t *testing.T, c *Client) {
	t.Helper()
	if err := c.CreateDB("perf smoke", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	base := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	agent := map[string]any{"@type": "Actor", "@id": "Actor/perf", "name": "perf", "actor_type": "agent"}
	if _, err := c.Post([]map[string]any{agent}, "perf", "agent", false); err != nil {
		t.Fatal(err)
	}
	var batch []map[string]any
	flush := func(label string) {
		if len(batch) == 0 {
			return
		}
		if _, err := c.Post(batch, "perf", "seed "+label, false); err != nil {
			t.Fatal(err)
		}
		batch = nil
	}
	n := 0
	for p := 0; p < 5; p++ {
		flush(fmt.Sprintf("projects-%d", p))
		batch = append(batch, map[string]any{"@type": "Project", "@id": fmt.Sprintf("Project/perf-%d", p),
			"name": fmt.Sprintf("perf-%d", p)})
		for s := 0; s < 120; s++ {
			sessID := fmt.Sprintf("Session/p%d-s%03d", p, s)
			batch = append(batch, map[string]any{"@type": "Session", "@id": sessID,
				"actor": "Actor/perf", "project": fmt.Sprintf("Project/perf-%d", p),
				"started_at": base, "summary": "perf session"})
			if len(batch) >= 400 {
				flush("batch")
			}
			for a := 0; a < 7; a++ {
				actID := fmt.Sprintf("Activity/p%d-s%03d-a%d", p, s, a)
				batch = append(batch, map[string]any{"@type": "Activity", "@id": actID,
					"kind": "fix", "summary": fmt.Sprintf("perf activity %d in project %d", a, p),
					"at": base, "session": sessID,
					"mentions": []any{}, "produced": []any{}, "related_to": []any{}})
				batch = append(batch, map[string]any{"@type": "Knowledge",
					"@id":       fmt.Sprintf("Knowledge/p%d-s%03d-a%d", p, s, a),
					"statement": fmt.Sprintf("perf lesson %d about terminusdb indexing", a),
					"at":        base, "discovered_in": actID, "about": []any{}})
				n += 2
				if len(batch) >= 400 {
					flush("batch")
				}
			}
			n++
		}
	}
	flush("final")
	t.Logf("seeded %d documents in %s", n+2, time.Since(start))
}

// oldFetchGraph is the pre-migration strategy, reimplemented from the
// removed code for the before/after comparison: seven Lists + the
// client-side project/days filter chain.
func oldFetchGraph(c *Client, opts GraphOptions) (GraphJSON, error) {
	agents, err := c.Actors()
	if err != nil {
		return GraphJSON{}, err
	}
	projects, err := c.Projects()
	if err != nil {
		return GraphJSON{}, err
	}
	sessions, err := c.Sessions()
	if err != nil {
		return GraphJSON{}, err
	}
	activities, err := c.Activities()
	if err != nil {
		return GraphJSON{}, err
	}
	knowledge, err := c.KnowledgeDocs()
	if err != nil {
		return GraphJSON{}, err
	}
	concepts, err := c.Concepts()
	if err != nil {
		return GraphJSON{}, err
	}
	artifacts, err := c.Artifacts()
	if err != nil {
		return GraphJSON{}, err
	}
	if opts.ProjectID != "" {
		keepSessions := map[string]bool{}
		keptSessions := []Session{}
		for _, s := range sessions {
			if s.ProjectID() == opts.ProjectID {
				keptSessions = append(keptSessions, s)
				keepSessions[s.ID()] = true
			}
		}
		sessions = keptSessions
		keptActs := map[string]bool{}
		keptActivities := []Activity{}
		for _, a := range activities {
			if keepSessions[a.SessionID()] {
				keptActivities = append(keptActivities, a)
				keptActs[a.ID()] = true
			}
		}
		activities = keptActivities
		keptKnowledge := []Knowledge{}
		for _, k := range knowledge {
			if k.DiscoveredIn() != "" && keptActs[k.DiscoveredIn()] {
				keptKnowledge = append(keptKnowledge, k)
			}
		}
		knowledge = keptKnowledge
	}
	if opts.Days > 0 {
		cutoff := timeNowUTCAddDays(-opts.Days)
		activities = activitiesAfter(activities, cutoff)
		knowledge = knowledgeAfter(knowledge, cutoff)
	}
	return BuildGraph(agents, projects, sessions, activities, knowledge, concepts, artifacts, nil, nil), nil
}

// oldCollectWorkstream is the pre-migration /timeline strategy: three full
// Lists + client-side project scoping.
func oldCollectWorkstream(c *Client, projectID string) (WorkstreamData, error) {
	raw, found, err := c.GetOne(projectID)
	if err != nil {
		return WorkstreamData{}, err
	}
	if !found || typeOf(raw) != "Project" {
		return WorkstreamData{}, errProjectNotFound(projectID)
	}
	sessions, err := c.Sessions()
	if err != nil {
		return WorkstreamData{}, err
	}
	activities, err := c.Activities()
	if err != nil {
		return WorkstreamData{}, err
	}
	knowledge, err := c.KnowledgeDocs()
	if err != nil {
		return WorkstreamData{}, err
	}
	d := WorkstreamData{Project: parseProject(raw),
		Sessions: []Session{}, Activities: []Activity{}, Knowledge: []Knowledge{}}
	sessIDs := map[string]bool{}
	for _, s := range sessions {
		if s.ProjectID() == projectID {
			d.Sessions = append(d.Sessions, s)
			sessIDs[s.ID()] = true
		}
	}
	actIDs := map[string]bool{}
	for _, a := range activities {
		if sessIDs[a.SessionID()] {
			d.Activities = append(d.Activities, a)
			actIDs[a.ID()] = true
		}
	}
	for _, k := range knowledge {
		if k.DiscoveredIn() != "" && actIDs[k.DiscoveredIn()] {
			d.Knowledge = append(d.Knowledge, k)
		}
	}
	return d, nil
}

// TestPerfSmoke times the WOQL-backed graph/workstream/context fetches on a
// ≥5k-document throwaway database and compares against the old strategy.
// Report-only (t.Logf); never gates CI. Run:
//
//	AGLOG_PERF_SMOKE=1 go test ./internal/ -run TestPerfSmoke -count=1 -v
func TestPerfSmoke(t *testing.T) {
	if os.Getenv("AGLOG_PERF_SMOKE") == "" {
		t.Skip("set AGLOG_PERF_SMOKE=1 to run the performance smoke (report only)")
	}
	c := testClient(t)
	seedPerfDB(t, c)

	bench := func(name string, run func() int) {
		start := time.Now()
		n := run()
		t.Logf("%-42s %8d items  %s", name, n, time.Since(start).Round(time.Millisecond))
	}

	// --- new WOQL-backed paths ---
	bench("graph (new, unfiltered)", func() int {
		g, err := FetchGraph(c, GraphOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return len(g.Nodes)
	})
	bench("graph (new, project filter)", func() int {
		g, err := FetchGraph(c, GraphOptions{ProjectID: "Project/perf-2"})
		if err != nil {
			t.Fatal(err)
		}
		return len(g.Nodes)
	})
	bench("graph (new, days=1 window)", func() int {
		g, err := FetchGraph(c, GraphOptions{Days: 1})
		if err != nil {
			t.Fatal(err)
		}
		return len(g.Nodes)
	})
	bench("workstream (new, one project)", func() int {
		d, err := CollectWorkstream(c, "Project/perf-2", 0, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(d.Sessions) + len(d.Activities) + len(d.Knowledge)
	})
	bench("context fallback (new seam)", func() int {
		k, a, _, _, err := contextDocs(c, "terminusdb indexing", 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(k) + len(a)
	})

	// --- old list-then-filter strategy for comparison ---
	bench("graph (old, unfiltered)", func() int {
		g, err := oldFetchGraph(c, GraphOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return len(g.Nodes)
	})
	bench("graph (old, project filter)", func() int {
		g, err := oldFetchGraph(c, GraphOptions{ProjectID: "Project/perf-2"})
		if err != nil {
			t.Fatal(err)
		}
		return len(g.Nodes)
	})
	bench("workstream (old, one project)", func() int {
		d, err := oldCollectWorkstream(c, "Project/perf-2")
		if err != nil {
			t.Fatal(err)
		}
		return len(d.Sessions) + len(d.Activities) + len(d.Knowledge)
	})
}
