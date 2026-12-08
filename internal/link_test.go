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
	"errors"
	"fmt"
	"strings"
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
		{"@type": "Actor", "@id": "Actor/gate", "name": "gate", "actor_type": "agent"},
		{"@type": "Session", "@id": "Session/gate", "actor": "Actor/gate", "started_at": nowUTC()},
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
		{"@type": "Actor", "@id": "Actor/gate", "name": "gate", "actor_type": "agent"},
		{"@type": "Session", "@id": "Session/gate", "actor": "Actor/gate", "started_at": nowUTC()},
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

// Link-whitelist completion (schema 18e/18f edges): Session.parent and the
// three Repository edges exist in the schema but were absent from
// predicateCardinality, so they could not be curated post-hoc. These tests
// were written RED — all three predicates failed with predicate_not_allowed
// before the whitelist amendment.

// seedLinkWhitelistDB provisions a throwaway DB with the subject/object kinds
// the new predicates need (two+ Sessions, a Project, Repositories, an
// Activity) and points AGLOG_DB at it so CmdLink hits the same database.
func seedLinkWhitelistDB(t *testing.T) *Client {
	t.Helper()
	c := testClient(t)
	t.Setenv("AGLOG_DB", c.cfg.DB)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	seed := []map[string]any{
		{"@type": "Actor", "@id": "Actor/wl", "name": "wl", "actor_type": "agent"},
		{"@type": "Session", "@id": "Session/wl-a", "actor": "Actor/wl", "started_at": nowUTC()},
		{"@type": "Session", "@id": "Session/wl-b", "actor": "Actor/wl", "started_at": nowUTC()},
		{"@type": "Session", "@id": "Session/wl-c", "actor": "Actor/wl", "started_at": nowUTC()},
		{"@type": "Project", "@id": "Project/wl", "name": "wl", "started_at": nowUTC()},
		{"@type": "Repository", "@id": "Repository/wl-one", "name": "wl-one"},
		{"@type": "Repository", "@id": "Repository/wl-two", "name": "wl-two"},
		{"@type": "Activity", "@id": "Activity/wl", "kind": "implement", "summary": "wl seed",
			"at": nowUTC(), "session": "Session/wl-a",
			"mentions": []string{}, "produced": []string{}, "related_to": []string{}},
	}
	if _, err := c.Post(seed, "wl", "seed link whitelist gate", false); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestLinkParentSessionEdge: `aglog link <Session-A> parent <Session-B>`
// lands the Session→Session delegation edge; single-valued replace
// semantics; referential integrity (nonexistent object → ErrNotFound).
func TestLinkParentSessionEdge(t *testing.T) {
	c := seedLinkWhitelistDB(t)

	if err := CmdLink([]string{"Session/wl-a", "parent", "Session/wl-b"}); err != nil {
		t.Fatalf("aglog link Session/wl-a parent Session/wl-b: %v", err)
	}
	doc, found, err := c.GetOne("Session/wl-a")
	if err != nil || !found {
		t.Fatalf("reread subject: found=%v err=%v", found, err)
	}
	if got := str(doc, "parent"); got != "Session/wl-b" {
		t.Fatalf("parent edge not landed: %v", doc["parent"])
	}

	// single-valued: relinking to wl-c replaces wl-b, exactly one edge
	if err := CmdLink([]string{"Session/wl-a", "parent", "Session/wl-c"}); err != nil {
		t.Fatalf("replace parent: %v", err)
	}
	doc, _, _ = c.GetOne("Session/wl-a")
	if got := str(doc, "parent"); got != "Session/wl-c" {
		t.Fatalf("parent must be replaced, got %q (doc: %v)", got, doc["parent"])
	}

	// referential integrity: nonexistent object → ErrNotFound
	_, err = ApplyLink(c, "Session/wl-a", "parent", "Session/does-not-exist", "wl")
	if !errors.Is(err, ErrNotFound) || err.Error() != "object Session/does-not-exist not found" {
		t.Fatalf("object miss: %v", err)
	}
}

// TestLinkRepositoryEdge: `repository` (single-valued) lands the edge on both
// classes that declare it — Session.repository and Artifact.repository.
func TestLinkRepositoryEdge(t *testing.T) {
	c := seedLinkWhitelistDB(t)

	res, err := ApplyLink(c, "Session/wl-a", "repository", "Repository/wl-one", "wl")
	if err != nil || res != "linked" {
		t.Fatalf("session repository link: res=%q err=%v", res, err)
	}
	doc, found, err := c.GetOne("Session/wl-a")
	if err != nil || !found || str(doc, "repository") != "Repository/wl-one" {
		t.Fatalf("repository edge not landed: found=%v doc=%v err=%v", found, doc, err)
	}

	if _, err := c.Post([]map[string]any{
		{"@type": "Artifact", "@id": "Artifact/wl", "locator": "wl.bin", "at": nowUTC()},
	}, "wl", "artifact seed", false); err != nil {
		t.Fatal(err)
	}
	res, err = ApplyLink(c, "Artifact/wl", "repository", "Repository/wl-one", "wl")
	if err != nil || res != "linked" {
		t.Fatalf("artifact repository link: res=%q err=%v", res, err)
	}
	doc, _, _ = c.GetOne("Artifact/wl")
	if got := str(doc, "repository"); got != "Repository/wl-one" {
		t.Fatalf("artifact repository edge not landed: %v", doc["repository"])
	}
}

// TestLinkRepositoriesSetEdge: Project.repositories is a Set — two links
// append, a duplicate is idempotent (already_linked, no error, still 2 edges).
func TestLinkRepositoriesSetEdge(t *testing.T) {
	c := seedLinkWhitelistDB(t)

	res, err := ApplyLink(c, "Project/wl", "repositories", "Repository/wl-one", "wl")
	if err != nil || res != "linked" {
		t.Fatalf("first repositories link: res=%q err=%v", res, err)
	}
	res, err = ApplyLink(c, "Project/wl", "repositories", "Repository/wl-two", "wl")
	if err != nil || res != "linked" {
		t.Fatalf("second repositories link: res=%q err=%v", res, err)
	}
	doc, found, err := c.GetOne("Project/wl")
	if err != nil || !found {
		t.Fatalf("reread project: found=%v err=%v", found, err)
	}
	if got := idList(doc, "repositories"); len(got) != 2 {
		t.Fatalf("repositories must hold 2 edges, got %v", got)
	}

	// idempotent duplicate: no error, single edge, result already_linked
	res, err = ApplyLink(c, "Project/wl", "repositories", "Repository/wl-one", "wl")
	if err != nil || res != "already_linked" {
		t.Fatalf("duplicate repositories link: res=%q err=%v", res, err)
	}
	doc, _, _ = c.GetOne("Project/wl")
	if got := idList(doc, "repositories"); len(got) != 2 {
		t.Fatalf("duplicate edge appended: %v", got)
	}
}

// TestLinkWrongTypeSchemaCheck: the whitelist is per-predicate, not
// per-subject/object type — the store's schema check catches wrong-type
// edges per transaction. Activity has no parent property, and Session.parent
// must point at a Session, not a Repository: both must error cleanly.
func TestLinkWrongTypeSchemaCheck(t *testing.T) {
	c := seedLinkWhitelistDB(t)

	_, err := ApplyLink(c, "Activity/wl", "parent", "Session/wl-b", "wl")
	if err == nil {
		t.Fatal("parent on an Activity must be rejected by the server-side schema check")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrPredicateNotAllowed) {
		t.Fatalf("wrong-subject-type is a schema error, not a sentinel miss: %v", err)
	}
	if !strings.Contains(err.Error(), "WOQLSchemaCheckFailure") || !strings.Contains(err.Error(), `"invalid_predicate"`) {
		t.Fatalf("wrong-subject-type must be an invalid_predicate schema failure: %v", err)
	}

	_, err = ApplyLink(c, "Session/wl-a", "parent", "Repository/wl-one", "wl")
	if err == nil {
		t.Fatal("parent pointing at a Repository must be rejected by the server-side schema check")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrPredicateNotAllowed) {
		t.Fatalf("wrong-object-type is a schema error, not a sentinel miss: %v", err)
	}
	if !strings.Contains(err.Error(), "WOQLSchemaCheckFailure") || !strings.Contains(err.Error(), `"instance_not_of_class"`) {
		t.Fatalf("wrong-object-type must be an instance_not_of_class schema failure: %v", err)
	}
}

// TestServeLinkParent: POST /api/v1/link shares ApplyLink, so the serve
// endpoint gets the new predicates for free — pin parent through the HTTP
// handler (spec §3.2: link is the only write).
func TestServeLinkParent(t *testing.T) {
	ts := serveSetup(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Serve Test"}); err != nil {
		t.Fatal(err)
	}
	ss, err := NewClient(LoadConfig()).Sessions()
	if err != nil || len(ss) != 2 {
		t.Fatalf("sessions: %d err=%v", len(ss), err)
	}
	code, body := httpPostJSON(t, ts.URL+"/api/v1/link", map[string]string{
		"subject": ss[0].ID(), "predicate": "parent", "object": ss[1].ID(), "author": "desktop",
	})
	if code != 200 || !strings.Contains(body, `"result": "linked"`) {
		t.Fatalf("serve link parent: %d %s", code, body)
	}
	code, body = httpBody(t, ts.URL+"/api/v1/doc?id="+ss[0].ID())
	if code != 200 || !strings.Contains(body, "parent") || !strings.Contains(body, ss[1].ID()) {
		t.Fatalf("serve doc after parent link: %d %s", code, body)
	}
}

// TestLinkArtifactReferencesAndPartOf pins the migration-007 whitelist
// additions: references is a Set (add-only, deduped), part_of is
// single-valued (replace-on-change) and now covers Artifact→Artifact.
func TestLinkArtifactReferencesAndPartOf(t *testing.T) {
	c := seedLinkWhitelistDB(t)
	if _, err := c.Post([]map[string]any{
		{"@type": "Artifact", "@id": "Artifact/wl", "locator": "wl.bin", "at": nowUTC()},
		{"@type": "Artifact", "@id": "Artifact/wl-2", "locator": "wl-2.bin", "at": nowUTC()},
		{"@type": "Artifact", "@id": "Artifact/wl-3", "locator": "wl-3.bin", "at": nowUTC()},
	}, "wl", "artifact link targets", false); err != nil {
		t.Fatal(err)
	}
	if res, err := ApplyLink(c, "Artifact/wl", "references", "Artifact/wl-2", "wl"); err != nil || res != "linked" {
		t.Fatalf("references link: res=%q err=%v", res, err)
	}
	if res, err := ApplyLink(c, "Artifact/wl", "references", "Artifact/wl-2", "wl"); err != nil || res != "already_linked" {
		t.Fatalf("references must be Set-deduped: res=%q err=%v", res, err)
	}
	if res, err := ApplyLink(c, "Artifact/wl", "part_of", "Artifact/wl-2", "wl"); err != nil || res != "linked" {
		t.Fatalf("part_of link: res=%q err=%v", res, err)
	}
	if res, err := ApplyLink(c, "Artifact/wl", "part_of", "Artifact/wl-3", "wl"); err != nil || res != "linked" {
		t.Fatalf("part_of replace: res=%q err=%v", res, err)
	}
	doc, found, err := c.GetOne("Artifact/wl")
	if err != nil || !found {
		t.Fatalf("artifact missing: found=%v err=%v", found, err)
	}
	refs := idList(doc, "references")
	if len(refs) != 1 || refs[0] != "Artifact/wl-2" {
		t.Fatalf("references Set must hold exactly one edge: %v", refs)
	}
	if str(doc, "part_of") != "Artifact/wl-3" {
		t.Fatalf("single-valued part_of must replace the old target: %v", doc["part_of"])
	}
}
