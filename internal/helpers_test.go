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
