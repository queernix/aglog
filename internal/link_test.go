package internal

// Live concurrency regression gates for ApplyLink (plan Task 18d).
// These run against a throwaway test database on the local TerminusDB and
// pin the multi-agent contract:
//   (b) concurrent links from one subject to N DIFFERENT objects lose no
//       updates (the Set field ends with exactly N edges)
//   (c) N concurrent adds of the SAME edge stay idempotent (no error,
//       exactly 1 edge — Set semantics)
// They use a start-channel barrier (no sleeps) so goroutines hit the DB as
// simultaneously as the runtime allows.

import (
	"fmt"
	"sync"
	"testing"
)

// seedLinkDB provisions a throwaway DB with one Activity and n Concepts,
// returning the client, the Activity id and the Concept ids.
func seedLinkDB(t *testing.T, n int) (*Client, string, []string) {
	t.Helper()
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	seed := []map[string]any{
		{"@type": "Agent", "@id": "Agent/gate", "name": "gate"},
		{"@type": "Session", "@id": "Session/gate", "agent": "Agent/gate", "started_at": nowUTC()},
		{"@type": "Activity", "@id": "Activity/gate", "kind": "implement",
			"summary": "link gate seed", "at": nowUTC(), "session": "Session/gate",
			"mentions": []string{}, "produced": []string{}, "related_to": []string{}},
	}
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		ids[i] = fmt.Sprintf("Concept/gate-%d", i)
		seed = append(seed, map[string]any{"@type": "Concept", "@id": ids[i],
			"label": fmt.Sprintf("gate-%d", i)})
	}
	if _, err := c.Post(seed, "gate", "seed link gate", false); err != nil {
		t.Fatal(err)
	}
	return c, "Activity/gate", ids
}

// TestConcurrentApplyLinkDistinctConcepts: 8 goroutines concurrently link
// one Activity to 8 DIFFERENT Concepts via mentions. All must succeed and
// the Activity must end with exactly 8 mentions — a read-modify-write link
// mutation loses updates here; only a single atomic edge mutation passes.
func TestConcurrentApplyLinkDistinctConcepts(t *testing.T) {
	const n = 8
	c, subject, objects := seedLinkDB(t, n)

	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = ApplyLink(c, subject, "mentions", objects[i], "gate")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d linking %s: %v", i, objects[i], err)
		}
	}
	doc, found, err := c.GetOne(subject)
	if err != nil || !found {
		t.Fatalf("reread subject: found=%v err=%v", found, err)
	}
	if got := len(idList(doc, "mentions")); got != n {
		t.Fatalf("lost updates: subject has %d mentions, want exactly %d", got, n)
	}
}

// TestConcurrentApplyLinkSameEdge: 8 concurrent adds of the SAME edge must
// not error and must leave exactly 1 mention (Set idempotence under a
// create-create race on the edge).
func TestConcurrentApplyLinkSameEdge(t *testing.T) {
	const n = 8
	c, subject, objects := seedLinkDB(t, 1)

	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = ApplyLink(c, subject, "mentions", objects[0], "gate")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d linking same edge: %v", i, err)
		}
	}
	doc, found, err := c.GetOne(subject)
	if err != nil || !found {
		t.Fatalf("reread subject: found=%v err=%v", found, err)
	}
	if got := len(idList(doc, "mentions")); got != 1 {
		t.Fatalf("Set idempotence violated: %d mentions, want exactly 1", got)
	}
}

// TestApplyLinkSingleValuedReplace pins the migrated single-valued path
// (plan Task 18d): linking a single-cardinality predicate replaces the
// current edge atomically (exactly one value after relinking, old value
// gone), re-linking the same value is a harmless no-op that still reports
// "linked", and the document API keeps reading the doc (no cardinality
// corruption from the delete+add transaction).
func TestApplyLinkSingleValuedReplace(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	seed := []map[string]any{
		{"@type": "Agent", "@id": "Agent/gate", "name": "gate"},
		{"@type": "Session", "@id": "Session/gate", "agent": "Agent/gate", "started_at": nowUTC()},
		{"@type": "Project", "@id": "Project/gate-0", "name": "gate-0", "started_at": nowUTC()},
		{"@type": "Project", "@id": "Project/gate-1", "name": "gate-1", "started_at": nowUTC()},
	}
	if _, err := c.Post(seed, "gate", "seed single-valued gate", false); err != nil {
		t.Fatal(err)
	}

	res, err := ApplyLink(c, "Session/gate", "project", "Project/gate-0", "gate")
	if err != nil || res != "linked" {
		t.Fatalf("first link: res=%q err=%v", res, err)
	}
	doc, found, err := c.GetOne("Session/gate")
	if err != nil || !found || str(doc, "project") != "Project/gate-0" {
		t.Fatalf("project not linked: found=%v doc=%v err=%v", found, doc, err)
	}

	// replace: old edge must be gone, exactly one value remains
	res, err = ApplyLink(c, "Session/gate", "project", "Project/gate-1", "gate")
	if err != nil || res != "linked" {
		t.Fatalf("replace link: res=%q err=%v", res, err)
	}
	doc, found, err = c.GetOne("Session/gate")
	if err != nil || !found {
		t.Fatalf("reread after replace: found=%v err=%v", found, err)
	}
	if got := str(doc, "project"); got != "Project/gate-1" {
		t.Fatalf("project must be replaced, got %q (doc: %v)", got, doc["project"])
	}

	// same value again: no error, still exactly one edge, still "linked"
	res, err = ApplyLink(c, "Session/gate", "project", "Project/gate-1", "gate")
	if err != nil || res != "linked" {
		t.Fatalf("same-value relink: res=%q err=%v", res, err)
	}
	doc, _, _ = c.GetOne("Session/gate")
	if got := str(doc, "project"); got != "Project/gate-1" {
		t.Fatalf("same-value relink changed the edge: %v", doc["project"])
	}
	if _, isList := doc["project"].([]any); isList {
		t.Fatalf("single-valued property must never hold a list: %v", doc["project"])
	}
}
