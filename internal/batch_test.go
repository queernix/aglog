package internal

import (
	"strings"
	"sync"
	"testing"
)

// Batch-aware create-race gates (plan Task 18h, the createRaceDoc
// generalization): the array POST is all-or-nothing, so a concurrent
// creator of ANY batched id fails the WHOLE flush with
// api:DocumentIdAlreadyExists. flush must re-read ALL batch ids, accept
// the winner for ids that now exist (idempotent ensure semantics — the
// winner IS the correct document), and retry with only the missing ones.

// TestWriteBatchRaceRecovery seeds a concurrent create between the GET
// pre-flight and the flush — the exact race createRaceDoc solves for
// single documents. The flush must still succeed, the winner's document
// must be kept (no duplicate), and the primary must land.
func TestWriteBatchRaceRecovery(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	b := newWriteBatch(c)
	ids := make([]string, 0, 3)
	for _, label := range []string{"Race One", "Race Two", "Race Three"} {
		id, err := b.addConcept(label)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// Seed the concurrent winner AFTER the pre-flight, BEFORE the flush:
	// the whole array POST must fail with DocumentIdAlreadyExists and the
	// flush must recover instead of surfacing the error.
	if _, err := c.Post([]map[string]any{
		{"@type": "Concept", "@id": "Concept/race-two", "label": "Race Two"},
	}, "racer", "racing create", false); err != nil {
		t.Fatal(err)
	}
	primary := map[string]any{
		"@type":     "Knowledge",
		"statement": "batch race recovery keeps one commit per event",
		"at":        nowUTC(),
		"about":     ids,
	}
	kid, err := b.flush(primary, "tester", "know: batch race recovery")
	if err != nil {
		t.Fatalf("flush did not recover the seeded create race: %v", err)
	}
	if !strings.HasPrefix(kid, "Knowledge/") {
		t.Fatalf("primary id = %q, want a Knowledge id", kid)
	}
	// The winner's document is kept — exactly one doc per batched id, no
	// duplicates from the failed first attempt.
	concepts, err := c.Concepts()
	if err != nil {
		t.Fatal(err)
	}
	if len(concepts) != 3 {
		t.Fatalf("want exactly 3 Concept documents (no duplicates), got %d", len(concepts))
	}
	for _, id := range ids {
		doc, found, err := c.GetOne(id)
		if err != nil || !found {
			t.Fatalf("%s missing after recovery (found=%v err=%v)", id, found, err)
		}
		if str(doc, "label") == "" {
			t.Fatalf("%s lost its label: %v", id, doc)
		}
	}
	if _, found, err := c.GetOne(kid); err != nil || !found {
		t.Fatalf("primary Knowledge missing (found=%v err=%v)", found, err)
	}
}

// TestConcurrentBatchFlushSameConcepts is the 18d live concurrency gate
// applied to the batch: N concurrent flushes whose batches overlap on
// the same NEW concept ids — every flush must succeed (losers recover),
// and the DB must end with exactly one Concept document per id.
func TestConcurrentBatchFlushSameConcepts(t *testing.T) {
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
	primaries := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			b := newWriteBatch(c)
			ids := make([]string, 0, 2)
			for _, label := range []string{"Batch Race", "Shared Concept"} {
				id, err := b.addConcept(label)
				if err != nil {
					errs[i] = err
					return
				}
				ids = append(ids, id)
			}
			primary := map[string]any{
				"@type":     "Knowledge",
				"statement": "concurrent batch flush",
				"at":        nowUTC(),
				"about":     ids,
			}
			<-start
			primaries[i], errs[i] = b.flush(primary, "tester", "know: concurrent batch flush")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d flush: %v", i, err)
		}
		if !strings.HasPrefix(primaries[i], "Knowledge/") {
			t.Fatalf("goroutine %d primary id = %q", i, primaries[i])
		}
	}
	concepts, err := c.Concepts()
	if err != nil {
		t.Fatal(err)
	}
	if len(concepts) != 2 {
		t.Fatalf("want exactly 2 Concept documents (no forks, no dups), got %d", len(concepts))
	}
	kdocs, err := c.KnowledgeDocs()
	if err != nil {
		t.Fatal(err)
	}
	if len(kdocs) != n {
		t.Fatalf("want %d Knowledge documents, got %d", n, len(kdocs))
	}
}
