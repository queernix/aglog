package internal

// Live concurrency regression gate for the Ensure* create race (plan Task 18d):
// N agents concurrently EnsureConcept the SAME id. All must succeed without
// error, the DB must end with exactly one Concept document, and the label
// must be the ORIGINAL label (no forked vocabulary, no half-created docs).
// Uses a start-channel barrier — no sleeps as synchronization.

import (
	"sync"
	"testing"
)

// TestEnsureRepository pins the EnsureRepository upsert contract (Task 18e):
// slug-canonical id, create with optional remote/path, idempotent re-run,
// Replace-on-drift for non-empty remote/path, and — the documented empty-arg
// rule — an empty remote/path LEAVES the stored value alone (so callers can
// update one field, and re-running without optional flags never erases data).
func TestEnsureRepository(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}

	// create: name slugified into the id (Lexical key contract Repository/<name>)
	id, err := EnsureRepository(c, "Ag Log", "https://example.com/aglog.git", "/Volumes/Development/hermes-rw/aglog")
	if err != nil {
		t.Fatal(err)
	}
	if id != "Repository/ag-log" {
		t.Fatalf("id = %q, want Repository/ag-log (canonical slug is the join key)", id)
	}
	doc, found, err := c.GetOne(id)
	if err != nil || !found {
		t.Fatalf("repository missing: found=%v err=%v", found, err)
	}
	if str(doc, "name") != "ag-log" || str(doc, "remote") != "https://example.com/aglog.git" ||
		str(doc, "path") != "/Volumes/Development/hermes-rw/aglog" {
		t.Fatalf("bad repository doc: %v", doc)
	}

	// idempotent re-run with identical args: no error, values unchanged
	if _, err := EnsureRepository(c, "ag-log", "https://example.com/aglog.git", "/Volumes/Development/hermes-rw/aglog"); err != nil {
		t.Fatal(err)
	}
	doc, _, _ = c.GetOne(id)
	if str(doc, "remote") != "https://example.com/aglog.git" || str(doc, "path") != "/Volumes/Development/hermes-rw/aglog" {
		t.Fatalf("idempotent re-run changed values: %v", doc)
	}

	// drift: non-empty remote overwrites; empty path PRESERVES the stored path
	if _, err := EnsureRepository(c, "ag-log", "git@example.com:aglog.git", ""); err != nil {
		t.Fatal(err)
	}
	doc, _, _ = c.GetOne(id)
	if str(doc, "remote") != "git@example.com:aglog.git" {
		t.Fatalf("drift replace failed: %v", doc)
	}
	if str(doc, "path") != "/Volumes/Development/hermes-rw/aglog" {
		t.Fatalf("empty path arg must leave the stored path alone: %v", doc)
	}

	// drift on path with empty remote: remote preserved
	if _, err := EnsureRepository(c, "ag-log", "", "/repos/aglog"); err != nil {
		t.Fatal(err)
	}
	doc, _, _ = c.GetOne(id)
	if str(doc, "remote") != "git@example.com:aglog.git" || str(doc, "path") != "/repos/aglog" {
		t.Fatalf("empty remote arg must leave the stored remote alone: %v", doc)
	}

	// both empty: pure no-op against stored values
	if _, err := EnsureRepository(c, "ag-log", "", ""); err != nil {
		t.Fatal(err)
	}
	doc, _, _ = c.GetOne(id)
	if str(doc, "remote") != "git@example.com:aglog.git" || str(doc, "path") != "/repos/aglog" {
		t.Fatalf("no-arg re-run must not erase remote/path: %v", doc)
	}

	// empty name is refused
	if _, err := EnsureRepository(c, "  ", "", ""); err == nil {
		t.Fatal("expected error for empty repository name")
	}
}

// TestConcurrentEnsureRepositorySameID is the 18d create-race gate applied to
// EnsureRepository: N concurrent creators of the same slug — all succeed, one
// document, drift merge keeps the union of the winner's fields.
func TestConcurrentEnsureRepositorySameID(t *testing.T) {
	const n = 8
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = EnsureRepository(c, "Race Repo", "https://example.com/race.git", "")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d EnsureRepository: %v", i, err)
		}
	}
	docs, err := c.List("Repository")
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("want exactly 1 Repository document, got %d", len(docs))
	}
	if idOf(docs[0]) != "Repository/race-repo" {
		t.Fatalf("bad id: %s", idOf(docs[0]))
	}
	if str(docs[0], "remote") != "https://example.com/race.git" {
		t.Fatalf("remote not intact after race: %v", docs[0])
	}
}

func TestConcurrentEnsureConceptSameID(t *testing.T) {
	const n = 8
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = EnsureConcept(c, "Race Concept")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d EnsureConcept: %v", i, err)
		}
	}
	concepts, err := c.Concepts()
	if err != nil {
		t.Fatal(err)
	}
	if len(concepts) != 1 {
		t.Fatalf("want exactly 1 Concept document, got %d", len(concepts))
	}
	if concepts[0].ID() != "Concept/race-concept" {
		t.Fatalf("bad id: %s", concepts[0].ID())
	}
	if concepts[0].Label() != "Race Concept" {
		t.Fatalf("label not intact: %q", concepts[0].Label())
	}
}
