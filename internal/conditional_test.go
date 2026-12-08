package internal

// Task 18j — concurrent-replace safety for the three read-then-replace
// (GET → mutate → document-PUT) paths: EnsureRepository's drift merge and
// the artifact commit pin / repository attach. RED-first: the interleave
// tests drive the production read+update internals with a deliberately
// STALE read — the exact window a concurrent writer creates — and assert
// BOTH writers' updates survive. Before 18j the second writer's wholesale
// PUT re-sent the stale document and silently reverted the first writer's
// field, so these tests failed (the clobber demonstrated in the failure
// messages); the per-field conditional WOQL replaces make the clobber
// structurally impossible and turn same-field contention into an explicit,
// counted conflict that re-reads, re-plans and retries.

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

// newDriftDB provisions a throwaway DB with the canonical schema.
func newDriftDB(t *testing.T) *Client {
	t.Helper()
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	return c
}

func seedDoc(t *testing.T, c *Client, doc map[string]any) {
	t.Helper()
	if _, err := c.Post([]map[string]any{doc}, "tester", "seed", false); err != nil {
		t.Fatal(err)
	}
}

// TestRepositoryDriftInterleave: writers A and B read the same Repository
// document; A drift-merges remote; B drift-merges path from its PRE-A read.
// The pre-18j wholesale PUT re-sent B's stale remote, silently reverting A's
// update; the per-field conditional replace leaves A's remote untouched —
// both updates survive.
func TestRepositoryDriftInterleave(t *testing.T) {
	c := newDriftDB(t)
	const id = "Repository/interleave"
	seedDoc(t, c, map[string]any{"@type": "Repository", "@id": id, "name": "interleave",
		"remote": "https://old.example/r.git"})

	docB, found, err := c.GetOne(id)
	if err != nil || !found {
		t.Fatalf("read B: found=%v err=%v", found, err)
	}

	// Writer A: drift-merges remote through the production path (fresh read).
	if _, err := EnsureRepository(c, "interleave", "https://a.example/r.git", ""); err != nil {
		t.Fatal(err)
	}
	// Writer B: drift-merges path from its PRE-A read.
	if _, err := applyRepositoryDrift(c, docB, id, "interleave", "", "/repos/b"); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := c.GetOne(id)
	if str(doc, "remote") != "https://a.example/r.git" {
		t.Fatalf("writer B's update silently reverted A's remote: %v", doc)
	}
	if str(doc, "path") != "/repos/b" {
		t.Fatalf("writer B's own path update lost: %v", doc)
	}
}

// TestArtifactPinAttachInterleave: writers A and B read the same Artifact
// document; A pins commit; B attaches the repository edge from its PRE-A
// read. The pre-18j wholesale PUT re-sent B's document without A's pin,
// silently erasing it; the per-field conditional replace touches only the
// repository edge — both updates survive.
func TestArtifactPinAttachInterleave(t *testing.T) {
	c := newDriftDB(t)
	const artID = "Artifact/interleave"
	seedDoc(t, c, map[string]any{"@type": "Artifact", "@id": artID, "locator": "interleave.go", "at": nowUTC()})
	seedDoc(t, c, map[string]any{"@type": "Repository", "@id": "Repository/interleave", "name": "interleave"})

	docB, found, err := c.GetOne(artID)
	if err != nil || !found {
		t.Fatalf("read B: found=%v err=%v", found, err)
	}

	// Writer A: pins the commit through the production path (fresh read).
	if _, err := attachArtifactCommit(c, artID, "aaa111", "writer-a"); err != nil {
		t.Fatal(err)
	}
	// Writer B: attaches the repository edge from its PRE-A read.
	if _, err := applyArtifactField(c, docB, artID, "repository", "Repository/interleave",
		true, "writer-b", "attach artifact repository Repository/interleave"); err != nil {
		t.Fatal(err)
	}

	doc, _, _ := c.GetOne(artID)
	if str(doc, "commit") != "aaa111" {
		t.Fatalf("writer B's update silently erased A's commit pin: %v", doc)
	}
	if str(doc, "repository") != "Repository/interleave" {
		t.Fatalf("writer B's own repository edge lost: %v", doc)
	}
}

// TestRepositoryDriftConflictRetry: B holds a stale read (remote=old) while
// A drifts remote to its own value. B's swap expects the old value, finds
// A's — an EXPLICIT conflict, exactly one; the driver re-reads, re-plans
// against A's value and lands B's (the documented non-empty-arg-wins
// semantics, now by decision and counted, not by silent accident).
func TestRepositoryDriftConflictRetry(t *testing.T) {
	c := newDriftDB(t)
	const id = "Repository/drift-conflict"
	seedDoc(t, c, map[string]any{"@type": "Repository", "@id": id, "name": "drift-conflict",
		"remote": "https://old.example/r.git"})

	docB, found, err := c.GetOne(id)
	if err != nil || !found {
		t.Fatalf("read B: found=%v err=%v", found, err)
	}

	// Writer A wins the field first (production path, fresh read).
	if _, err := EnsureRepository(c, "drift-conflict", "https://a.example/r.git", ""); err != nil {
		t.Fatal(err)
	}
	// Writer B drifts from the stale read.
	conflicts, err := applyRepositoryDrift(c, docB, id, "drift-conflict", "https://b.example/r.git", "")
	if err != nil {
		t.Fatal(err)
	}
	if conflicts != 1 {
		t.Fatalf("stale-read drift must conflict exactly once, got %d (pre-18j: the clobber was silent)", conflicts)
	}
	doc, _, _ := c.GetOne(id)
	if str(doc, "remote") != "https://b.example/r.git" {
		t.Fatalf("conflict retry must land B's remote, got: %v", doc)
	}
}

// TestArtifactPinConflictRetry: B holds a stale read (commit=old) while A
// pins its own hash. B's swap expects the old value, finds A's — an EXPLICIT
// conflict, exactly one; the driver re-reads, re-plans and lands B's pin
// (Task 18e/18f: the caller logging the artifact declares its pin).
func TestArtifactPinConflictRetry(t *testing.T) {
	c := newDriftDB(t)
	const artID = "Artifact/pin-conflict"
	seedDoc(t, c, map[string]any{"@type": "Artifact", "@id": artID, "locator": "pin.go", "at": nowUTC(),
		"commit": "old0000"})

	docB, found, err := c.GetOne(artID)
	if err != nil || !found {
		t.Fatalf("read B: found=%v err=%v", found, err)
	}

	// Writer A pins through the production path (fresh read).
	if _, err := attachArtifactCommit(c, artID, "aaa111", "writer-a"); err != nil {
		t.Fatal(err)
	}
	// Writer B pins from the stale read.
	conflicts, err := applyArtifactField(c, docB, artID, "commit", "bbb222",
		false, "writer-b", "pin artifact commit bbb222")
	if err != nil {
		t.Fatal(err)
	}
	if conflicts != 1 {
		t.Fatalf("stale-read pin must conflict exactly once, got %d (pre-18j: the clobber was silent)", conflicts)
	}
	doc, _, _ := c.GetOne(artID)
	if str(doc, "commit") != "bbb222" {
		t.Fatalf("conflict retry must land B's pin, got: %v", doc)
	}
}

// TestConcurrentPinAttachDriftStorm: real concurrency on shared documents —
// N writers each ensure the same repository (create race + drift merge),
// then pin the same commit and attach the same repository edge on the same
// artifact. Zero lost updates (every field every writer set is present at
// the end), zero duplicates (exactly one Repository document), no errors;
// same-field contention resolves through explicit conflicts, never through
// silent reversion.
func TestConcurrentPinAttachDriftStorm(t *testing.T) {
	const n = 8
	c := newDriftDB(t)
	const artID = "Artifact/storm"
	seedDoc(t, c, map[string]any{"@type": "Artifact", "@id": artID, "locator": "storm.go", "at": nowUTC()})

	start := make(chan struct{})
	errs := make([]error, n)
	conflicts := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if _, err := EnsureRepository(c, "Storm Repo", "https://storm.example/s.git", "/repos/storm"); err != nil {
				errs[i] = err
				return
			}
			cc, err := attachArtifactCommit(c, artID, "bead0123", fmt.Sprintf("storm-%d", i))
			if err != nil {
				errs[i] = err
				return
			}
			cr, err := attachArtifactRepository(c, artID, "Repository/storm-repo", fmt.Sprintf("storm-%d", i))
			if err != nil {
				errs[i] = err
				return
			}
			conflicts[i] = cc + cr
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d: %v", i, err)
		}
	}
	art, found, err := c.GetOne(artID)
	if err != nil || !found {
		t.Fatalf("artifact missing after storm: found=%v err=%v", found, err)
	}
	if str(art, "commit") != "bead0123" {
		t.Fatalf("commit pin lost in the storm: %v", art)
	}
	if str(art, "repository") != "Repository/storm-repo" {
		t.Fatalf("repository edge lost in the storm: %v", art)
	}
	repos, err := c.List("Repository")
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 {
		t.Fatalf("want exactly 1 Repository document (no duplicates), got %d", len(repos))
	}
	if str(repos[0], "remote") != "https://storm.example/s.git" || str(repos[0], "path") != "/repos/storm" {
		t.Fatalf("drift fields lost in the storm: %v", repos[0])
	}
	total := 0
	for _, cc := range conflicts {
		total += cc
	}
	t.Logf("storm of %d concurrent writers: %d explicit conflicts, all resolved", n, total)
}

// TestConditionalConflictSentinel pins the conflict's distinguishing shape:
// the losing transaction surfaces ErrConcurrentUpdate — both the stale-old
// swap and the guarded-add-over-an-appeared-field forms — and writes
// nothing, while a non-conflict failure (the schema check on a dangling
// object reference) stays a plain error that must NOT match the sentinel.
func TestConditionalConflictSentinel(t *testing.T) {
	c := newDriftDB(t)
	const id = "Repository/sentinel"
	seedDoc(t, c, map[string]any{"@type": "Repository", "@id": id, "name": "sentinel",
		"remote": "https://live.example/r.git", "path": "/repos/live"})

	// stale-old swap: the stored remote is not the claimed old value
	err := applyFieldUpdate(c, id, fieldUpdate{pred: "remote", old: "https://stale.example/r.git",
		new: "https://ours.example/r.git"}, "tester", "sentinel drift")
	if !errors.Is(err, ErrConcurrentUpdate) {
		t.Fatalf("stale-old swap must match ErrConcurrentUpdate, got: %v", err)
	}
	// guarded add of a field that exists (read as absent, appeared meanwhile)
	err = applyFieldUpdate(c, id, fieldUpdate{pred: "path", new: "/repos/ours"}, "tester", "sentinel drift")
	if !errors.Is(err, ErrConcurrentUpdate) {
		t.Fatalf("guarded add over an existing field must match ErrConcurrentUpdate, got: %v", err)
	}
	// neither conflicting transaction wrote anything
	doc, _, _ := c.GetOne(id)
	if str(doc, "remote") != "https://live.example/r.git" || str(doc, "path") != "/repos/live" {
		t.Fatalf("conflicting transactions must write nothing: %v", doc)
	}

	// a schema-check failure (dangling object reference) is a plain error
	seedDoc(t, c, map[string]any{"@type": "Artifact", "@id": "Artifact/sentinel", "locator": "s.go", "at": nowUTC()})
	err = applyFieldUpdate(c, "Artifact/sentinel", fieldUpdate{pred: "repository", new: "Repository/nope"},
		"tester", "sentinel attach")
	if err == nil || errors.Is(err, ErrConcurrentUpdate) {
		t.Fatalf("a real failure must not masquerade as a conflict: %v", err)
	}
}

// TestConditionalRetryExhaustion: a field contested on every attempt (the
// plan keeps proposing a swap whose old value never matches) exhausts the
// bounded retries and fails hard — the error wraps ErrConcurrentUpdate and
// reports the full conflict count, and nothing was ever written.
func TestConditionalRetryExhaustion(t *testing.T) {
	c := newDriftDB(t)
	const id = "Repository/contested"
	seedDoc(t, c, map[string]any{"@type": "Repository", "@id": id, "name": "contested",
		"remote": "https://live.example/r.git"})

	conflicts, err := applyConditional(c, id, "tester", "contested drift", nil,
		errors.New("missing"), func(map[string]any) []fieldUpdate {
			return []fieldUpdate{{pred: "remote", old: "https://never.example/r.git",
				new: "https://ours.example/r.git"}}
		})
	if err == nil || !errors.Is(err, ErrConcurrentUpdate) {
		t.Fatalf("exhaustion must be a hard error wrapping ErrConcurrentUpdate, got: %v", err)
	}
	if conflicts != maxConflictAttempts {
		t.Fatalf("conflict count = %d, want %d", conflicts, maxConflictAttempts)
	}
	doc, _, _ := c.GetOne(id)
	if str(doc, "remote") != "https://live.example/r.git" {
		t.Fatalf("a contested transaction must write nothing: %v", doc)
	}
}
