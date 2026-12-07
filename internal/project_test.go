package internal

// Project identity — the names/aliases strategy (migration 005 + `aglog
// project merge`/`rename` + alias-aware write-path resolution). Red-first
// tests for:
//
//   - `aglog project merge`: ONE atomic WOQL transaction re-homes every
//     reference (sessions, co_mention edges), unions the Set properties
//     (repositories, names — no loss), records the old project's name on
//     the target with its validity interval, and deletes the old node; the
//     engine's per-transaction referential integrity is the delete gate
//     (a remaining reference fails the WHOLE transaction — nothing lands).
//   - `aglog project rename`: the label moves, the id NEVER does (the slug
//     is the identity); the old name lands in the names set.
//   - Write-path resolution: a declared name resolves to the existing node
//     by slug, by current name, or by HISTORICAL ALIAS — the same declared
//     project never mints a second node, even after rename or merge.
//
// Live tests use throwaway DBs via the repo conventions (setupCmdDB /
// testClient); the dogfood DBs are never touched.

import (
	"strings"
	"testing"
)

// mergeFixture builds the merge corpus through the REAL CLI write paths:
// an old project ("Merge Old", renamed to "Merge Old Prime" so it carries a
// names-history entry) with a repository and two sessions + activities; a
// co-mention partner whose id sorts BEFORE the old project's (so the
// canonical pair edge has the partner as the subject — its co_mention set
// points AT the old node, the re-home case); a target with its own
// repository; and the pair edge (old↔target), which must NOT become a
// self-edge on the target after the merge.
func mergeFixture(t *testing.T) (*Client, string, string) {
	t.Helper()
	setupCmdDB(t)
	c := NewClient(LoadConfig())

	mustCmd := func(label string, fn func([]string) error, args []string) {
		t.Helper()
		if err := fn(args); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	}
	// Old project + first session.
	mustCmd("session start", CmdSession, []string{"start", "--actor", "hermes", "--project", "Merge Old", "--summary", "old project session"})
	st1, found, err := ReadState()
	if err != nil || !found {
		t.Fatalf("state after first start: %v %v", found, err)
	}
	if st1.ProjectID != "Project/merge-old" {
		t.Fatalf("first session must attach to Project/merge-old, got %s", st1.ProjectID)
	}
	// The old project carries a repository (Project.repositories).
	if _, err := EnsureRepository(c, "merge-old-repo", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := CmdLink([]string{"Project/merge-old", "repositories", "Repository/merge-old-repo"}); err != nil {
		t.Fatal(err)
	}
	// Second session on the old project.
	mustCmd("session start 2", CmdSession, []string{"start", "--actor", "hermes", "--project", "Merge Old", "--summary", "second session"})
	st2, _, _ := ReadState()
	if st2.ProjectID != "Project/merge-old" || st2.SessionID == st1.SessionID {
		t.Fatalf("second session must be a new session on Project/merge-old: %+v", st2)
	}
	// Activities on both sessions (realistic event load).
	mustCmd("log 1", CmdLog, []string{"--kind", "implement", "--summary", "worked on the old project", "--session", st1.SessionID})
	mustCmd("log 2", CmdLog, []string{"--kind", "verify", "--summary", "verified the old project", "--session", st2.SessionID})
	// The co-mention partner (id sorts before merge-old) + the pair edges.
	mustCmd("partner session", CmdSession, []string{"start", "--actor", "hermes", "--project", "Aaa Partner", "--summary", "partner session"})
	mustCmd("target session", CmdSession, []string{"start", "--actor", "hermes", "--project", "Merge Target", "--summary", "target session"})
	mustCmd("co-mention log 1", CmdLog, []string{"--kind", "document", "--summary", "partner and old co-mentioned",
		"--mentions", "Aaa Partner,Merge Old"})
	mustCmd("co-mention log 2", CmdLog, []string{"--kind", "document", "--summary", "old and target co-mentioned",
		"--mentions", "Merge Old,Merge Target"})
	// The target carries its own repository.
	if _, err := EnsureRepository(c, "merge-target-repo", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := CmdLink([]string{"Project/merge-target", "repositories", "Repository/merge-target-repo"}); err != nil {
		t.Fatal(err)
	}
	// Rename the old project so it carries a names-history entry pre-merge.
	mustCmd("rename", CmdProject, []string{"rename", "--project", "merge-old", "--name", "Merge Old Prime"})
	return c, st1.SessionID, st2.SessionID
}

// TestProjectMergeReHomesEverything is the merge transaction correctness
// gate: references re-homed, zero stragglers, alias recorded, old node
// gone — and the write path resolves the merged-away names onto the
// survivor (the fork that motivated the whole strategy cannot re-open).
func TestProjectMergeReHomesEverything(t *testing.T) {
	c, s1ID, s2ID := mergeFixture(t)

	if err := CmdProject([]string{"merge", "--from", "merge-old", "--into", "merge-target"}); err != nil {
		t.Fatalf("merge: %v", err)
	}

	// The old node is gone.
	if _, found, err := c.GetOne("Project/merge-old"); err != nil || found {
		t.Fatalf("Project/merge-old must be deleted after the merge (found=%v err=%v)", found, err)
	}
	// Every session that was on the old project now points at the target
	// (the fixture recorded both old-project session ids; the target's
	// own session stays on it — 3 sessions on the target in total).
	sessions, err := c.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	onTarget := map[string]bool{}
	for _, s := range sessions {
		if s.ProjectID() == "Project/merge-old" {
			t.Fatalf("session %s still references the deleted Project/merge-old", s.ID())
		}
		if s.ProjectID() == "Project/merge-target" {
			onTarget[s.ID()] = true
		}
	}
	if !onTarget[s1ID] || !onTarget[s2ID] {
		t.Fatalf("both old-project sessions must re-home onto the target: got %v", onTarget)
	}
	if len(onTarget) != 3 {
		t.Fatalf("want 3 sessions on the target (2 re-homed + the target's own), got %d", len(onTarget))
	}
	// The projects list lost exactly the old node.
	projects, err := c.Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 {
		t.Fatalf("want exactly 2 projects after the merge, got %d", len(projects))
	}
	var target Project
	for _, p := range projects {
		if p.ID() == "Project/merge-target" {
			target = p
		}
	}
	if target.ID() == "" {
		t.Fatal("Project/merge-target missing after merge")
	}
	// Set-property union, no loss: both repositories.
	if len(target.Repositories()) != 2 {
		t.Fatalf("target repositories must be the union (2), got %v", target.Repositories())
	}
	hasRepo := func(id string) bool {
		for _, r := range target.Repositories() {
			if r == id {
				return true
			}
		}
		return false
	}
	if !hasRepo("Repository/merge-old-repo") || !hasRepo("Repository/merge-target-repo") {
		t.Fatalf("repository union lost an entry: %v", target.Repositories())
	}
	// The names set carries the old project's history entry (from the
	// rename) AND the merge alias (its name at merge time) — 2 entries.
	if len(target.Names()) != 2 {
		t.Fatalf("target names must carry 2 entries (renamed history + merge alias), got %v", target.Names())
	}
	entries, err := c.NameEntries()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]NameEntry{}
	for _, e := range entries {
		byID[e.ID()] = e
	}
	var alias *NameEntry
	for _, id := range target.Names() {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("names entry %s has no NameEntry document", id)
		}
		if e.ValidTo() == "" {
			t.Fatalf("names entry %s must carry a closed interval (valid_to set): %+v", id, e)
		}
		if e.Name() == "Merge Old Prime" {
			alias = &e
		}
	}
	if alias == nil {
		t.Fatalf("the merge alias (name at merge time) is missing from the target names set: %v", target.Names())
	}
	if alias.ValidFrom() == "" {
		t.Fatalf("the merge alias must record when the name became current (valid_from), got %+v", alias)
	}
	// The co_mention edge that pointed AT the old node re-homes to the
	// target; the old node's own edge (old↔target) must NOT become a
	// self-edge.
	partner, found, err := c.GetOne("Project/aaa-partner")
	if err != nil || !found {
		t.Fatalf("Project/aaa-partner missing: %v %v", found, err)
	}
	com := idList(partner, "co_mention")
	if len(com) != 1 || com[0] != "Project/merge-target" {
		t.Fatalf("partner co_mention must re-home to the target, got %v", com)
	}
	for _, id := range target.CoMentions() {
		if id == "Project/merge-target" {
			t.Fatal("the merge must not create a co_mention self-edge on the target")
		}
	}
	// Provenance: the merge lands as ONE commit with a merge message.
	commits, err := c.Log(1)
	if err != nil || len(commits) != 1 {
		t.Fatalf("commit log: %v %v", commits, err)
	}
	if !strings.Contains(commits[0].Message, "project merge") {
		t.Fatalf("head commit must be the merge commit, got %q", commits[0].Message)
	}
	// THE FORK-CLOSING ASSERTION: a later session declaring the merged-away
	// name attaches to the SURVIVOR — the alias carried in the target's
	// names set resolves the identity; no second node is minted.
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Merge Old Prime"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ := ReadState()
	if st.ProjectID != "Project/merge-target" {
		t.Fatalf("declared merged-away name must resolve to the survivor Project/merge-target, got %s", st.ProjectID)
	}
	projects, err = c.Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 {
		t.Fatalf("the post-merge session must not mint a new project node: %d projects", len(projects))
	}
}

// TestProjectMergeDryRunWritesNothing: --dry-run reports the plan (counts
// per class) and lands NOTHING — no commit, no mutation.
func TestProjectMergeDryRunWritesNothing(t *testing.T) {
	c, _, _ := mergeFixture(t)
	before, err := c.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := CmdProject([]string{"merge", "--from", "merge-old", "--into", "merge-target", "--dry-run"}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	after, err := c.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("dry-run must not commit: %d commits before, %d after", len(before), len(after))
	}
	if _, found, _ := c.GetOne("Project/merge-old"); !found {
		t.Fatal("dry-run must not delete the old project")
	}
	sessions, err := c.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	oldSessions := 0
	for _, s := range sessions {
		if s.ProjectID() == "Project/merge-old" {
			oldSessions++
		}
	}
	if oldSessions != 2 {
		t.Fatalf("dry-run must not re-home sessions: %d still on old (want 2)", oldSessions)
	}
}

// TestProjectMergeIdempotentSafety: the merge command never mints, never
// half-lands — a nonexistent --from errors cleanly (including the re-run
// after a successful merge), --from == --into is refused, and missing
// flags are a usage error.
func TestProjectMergeIdempotentSafety(t *testing.T) {
	c, _, _ := mergeFixture(t)

	if err := CmdProject([]string{"merge", "--from", "merge-old", "--into", "merge-target"}); err != nil {
		t.Fatalf("merge: %v", err)
	}
	// Re-run: the old project no longer exists — a clean error, not a
	// partial write, not a silent success.
	err := CmdProject([]string{"merge", "--from", "merge-old", "--into", "merge-target"})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("re-running a landed merge must fail cleanly with not-found, got: %v", err)
	}
	// An unknown --into is also a clean not-found.
	if err := CmdProject([]string{"merge", "--from", "merge-target", "--into", "no-such-project"}); err == nil ||
		!strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown --into must fail cleanly, got: %v", err)
	}
	// Self-merge is refused.
	if err := CmdProject([]string{"merge", "--from", "merge-target", "--into", "merge-target"}); err == nil {
		t.Fatal("merging a project into itself must be refused")
	}
	// Missing flags are a usage error.
	if err := CmdProject([]string{"merge", "--from", "merge-target"}); err == nil {
		t.Fatal("merge without --into must be a usage error")
	}
	// Nothing above mutated the target.
	p, found, err := c.GetOne("Project/merge-target")
	if err != nil || !found {
		t.Fatalf("target must survive the refused merges: %v %v", found, err)
	}
	if len(idList(p, "names")) != 2 {
		t.Fatalf("target names mutated by refused merges: %v", p)
	}
}

// TestProjectMergeAtomicAssert pins the delete gate: the transaction that
// deletes the old node is the SAME transaction that re-homes references,
// and TerminusDB's per-transaction referential integrity refuses the
// whole thing when a reference would survive (probed live: HTTP 400
// api:WOQLSchemaCheckFailure, witness deleted_object_still_referenced).
// Sessions are re-homed set-at-a-time by the transaction itself (the
// read binds every session on From, whatever the plan recorded), so the
// deliberate-miss case is a co_mention edge the plan failed to re-home:
// the merge must abort ATOMICALLY — nothing lands, the old node and the
// edge survive untouched.
func TestProjectMergeAtomicAssert(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Post([]map[string]any{
		{"@type": "Actor", "@id": "Actor/hermes", "name": "hermes", "actor_type": "agent"},
		{"@type": "Project", "@id": "Project/old", "name": "Old", "started_at": "2026-12-01T00:00:00Z"},
		{"@type": "Project", "@id": "Project/target", "name": "Target", "started_at": "2026-12-01T00:00:00Z"},
		// partner holds a co_mention edge pointing AT the old node.
		{"@type": "Project", "@id": "Project/partner", "name": "Partner",
			"started_at": "2026-12-01T00:00:00Z", "co_mention": []any{"Project/old"}},
	}, "tester", "seed", false); err != nil {
		t.Fatal(err)
	}
	// The plan deliberately misses the partner's edge (the "unknown
	// reference" scenario): the transaction must refuse to delete the
	// still-referenced node.
	old, found, err := c.GetOne("Project/old")
	if err != nil || !found {
		t.Fatal("seed project")
	}
	target, found, err := c.GetOne("Project/target")
	if err != nil || !found {
		t.Fatal("seed target")
	}
	plan := &MergePlan{
		From: parseProject(old),
		Into: parseProject(target),
		Alias: NameEntry{id: NameEntryID("Project/target", "Old", "", "2026-12-07T00:00:00Z"),
			name: "Old", validFrom: "", validTo: "2026-12-07T00:00:00Z"},
	}
	if err := applyProjectMerge(c, plan, "tester"); err == nil {
		t.Fatal("the merge transaction must refuse to delete a still-referenced node")
	}
	// Nothing landed: the old node is intact and the partner's edge
	// untouched.
	if _, found, _ := c.GetOne("Project/old"); !found {
		t.Fatal("a refused merge must leave the old node in place")
	}
	p, found, _ := c.GetOne("Project/partner")
	if !found || len(idList(p, "co_mention")) != 1 || idList(p, "co_mention")[0] != "Project/old" {
		t.Fatalf("a refused merge must leave the co_mention edge untouched: %v", p)
	}
	// The well-formed plan (the edge re-homed) succeeds — the same corpus,
	// the same transaction, now with the reference covered.
	plan.CoReHomes = []coMentionReHome{{subject: "Project/partner"}}
	if err := applyProjectMerge(c, plan, "tester"); err != nil {
		t.Fatalf("the complete plan must land: %v", err)
	}
	if _, found, _ := c.GetOne("Project/old"); found {
		t.Fatal("the complete plan must delete the old node")
	}
	p, _, _ = c.GetOne("Project/partner")
	if len(idList(p, "co_mention")) != 1 || idList(p, "co_mention")[0] != "Project/target" {
		t.Fatalf("the partner's edge must re-home to the target: %v", p)
	}
}

// TestProjectRenameRecordsHistory: rename moves the LABEL, never the id;
// the old name lands in the names set with its validity interval; a rename
// to the current name is a no-op.
func TestProjectRenameRecordsHistory(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Rename Me"}); err != nil {
		t.Fatal(err)
	}

	if err := CmdProject([]string{"rename", "--project", "rename-me", "--name", "Rename Me Prime"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	doc, found, err := c.GetOne("Project/rename-me")
	if err != nil || !found {
		t.Fatalf("the id must NEVER change on rename (Project/rename-me): %v %v", found, err)
	}
	if str(doc, "name") != "Rename Me Prime" {
		t.Fatalf("label must move: %v", doc)
	}
	names := idList(doc, "names")
	if len(names) != 1 {
		t.Fatalf("rename must record exactly one history entry, got %v", names)
	}
	entry, found, err := c.GetOne(names[0])
	if err != nil || !found || typeOf(entry) != "NameEntry" {
		t.Fatalf("the history entry must be a NameEntry document: %v", entry)
	}
	if str(entry, "name") != "Rename Me" {
		t.Fatalf("history entry must carry the OLD name: %v", entry)
	}
	if str(entry, "valid_from") == "" || str(entry, "valid_to") == "" {
		t.Fatalf("history entry must carry the validity interval: %v", entry)
	}
	renameAt := str(entry, "valid_to")

	// Renaming to the CURRENT name is a no-op: no new entry, no commit.
	commitsBefore, err := c.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := CmdProject([]string{"rename", "--project", "rename-me", "--name", "Rename Me Prime"}); err != nil {
		t.Fatalf("no-op rename: %v", err)
	}
	commitsAfter, err := c.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(commitsAfter) != len(commitsBefore) {
		t.Fatal("a no-op rename must not commit")
	}
	doc, _, _ = c.GetOne("Project/rename-me")
	if len(idList(doc, "names")) != 1 {
		t.Fatalf("no-op rename must not add history: %v", doc)
	}

	// Rename back: a second entry, chained from the first (the interval
	// continuity: valid_from == the previous rename's valid_to).
	if err := CmdProject([]string{"rename", "--project", "Project/rename-me", "--name", "Rename Me"}); err != nil {
		t.Fatalf("rename back: %v", err)
	}
	doc, _, _ = c.GetOne("Project/rename-me")
	names = idList(doc, "names")
	if len(names) != 2 {
		t.Fatalf("second rename must record a second history entry, got %v", names)
	}
	for _, id := range names {
		e, _, _ := c.GetOne(id)
		if str(e, "name") == "Rename Me Prime" && str(e, "valid_from") != renameAt {
			t.Fatalf("interval must chain: valid_from %q must equal the first rename's valid_to %q",
				str(e, "valid_from"), renameAt)
		}
	}
}

// TestProjectResolutionNeverMintsTwice: the write path resolves a declared
// name onto the EXISTING node — by slug, by current name, and by historical
// alias — so the same declared project never mints a second node.
func TestProjectResolutionNeverMintsTwice(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Resolve Target"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdProject([]string{"rename", "--project", "resolve-target", "--name", "Resolve Prime"}); err != nil {
		t.Fatal(err)
	}
	// Current name (different slug than the id) resolves to the node.
	id, err := EnsureProject(c, "Resolve Prime", "")
	if err != nil {
		t.Fatal(err)
	}
	if id != "Project/resolve-target" {
		t.Fatalf("current-name resolution must find Project/resolve-target, got %s", id)
	}
	// The historical alias resolves too.
	id, err = EnsureProject(c, "Resolve Target", "")
	if err != nil {
		t.Fatal(err)
	}
	if id != "Project/resolve-target" {
		t.Fatalf("alias resolution must find Project/resolve-target, got %s", id)
	}
	// The writeBatch path (session start) resolves as well.
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Resolve Prime"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ := ReadState()
	if st.ProjectID != "Project/resolve-target" {
		t.Fatalf("session start must resolve the current name onto the existing node, got %s", st.ProjectID)
	}
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Resolve Target"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ = ReadState()
	if st.ProjectID != "Project/resolve-target" {
		t.Fatalf("session start must resolve the alias onto the existing node, got %s", st.ProjectID)
	}
	projects, err := c.Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 {
		t.Fatalf("the declared variants must all resolve onto ONE node, got %d projects", len(projects))
	}
	// A genuinely new name still creates.
	id, err = EnsureProject(c, "Resolve Brand New", "")
	if err != nil {
		t.Fatal(err)
	}
	if id != "Project/resolve-brand-new" {
		t.Fatalf("a new name creates at its slug: %s", id)
	}
	// A name that normalizes to an empty slug is refused — never a
	// broken Project/ node.
	if _, err := EnsureProject(c, "!!!", ""); err == nil {
		t.Fatal("an empty-slug project name must be refused")
	}
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "!!!"}); err == nil {
		t.Fatal("session start with an empty-slug project name must be refused")
	}
}
