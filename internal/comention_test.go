package internal

// Co-mention derivation (the Project↔Project provenance edge): when ONE
// write (an Activity via --mentions, a Knowledge via --about) mentions 2+
// EXISTING Projects — a mention label whose slug matches a Project id —
// the pairwise project edges are derived at write time with the
// co_mention predicate, canonicalized one edge per unordered pair.
// These tests were written RED against the pre-derivation code: the
// whitelist lacked co_mention (predicate_not_allowed), the schema lacked
// Project.co_mention, no derivation fired, and no backfill existed.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// --- pure: canonical pairwise edges ---------------------------------------

// TestCoMentionEdgesFor pins the pairwise construction: 2 projects yield 1
// canonical (sorted-direction) edge, 3 yield 3, duplicate labels collapse,
// and 0/1 project yield none. The edge is always directed
// lexicographically-smaller → larger so one unordered pair has exactly one
// stored shape.
func TestCoMentionEdgesFor(t *testing.T) {
	one := coMentionEdgesFor([]string{"Project/beta", "Project/alpha"})
	if len(one) != 1 || one[0].subject != "Project/alpha" || one[0].object != "Project/beta" {
		t.Fatalf("2 projects must yield the canonical sorted edge, got %v", one)
	}

	three := coMentionEdgesFor([]string{"Project/gamma", "Project/alpha", "Project/beta"})
	if len(three) != 3 {
		t.Fatalf("3 projects must yield 3 pair edges, got %v", three)
	}
	want := []coMentionEdge{
		{"Project/alpha", "Project/beta"},
		{"Project/alpha", "Project/gamma"},
		{"Project/beta", "Project/gamma"},
	}
	for i, e := range three {
		if e != want[i] {
			t.Fatalf("edges must be sorted for determinism: got %v", three)
		}
	}

	// duplicate ids collapse to one pair; a self-pair never fires
	dup := coMentionEdgesFor([]string{"Project/alpha", "Project/alpha"})
	if len(dup) != 0 {
		t.Fatalf("duplicate project ids must not yield an edge, got %v", dup)
	}

	if got := coMentionEdgesFor(nil); len(got) != 0 {
		t.Fatalf("no projects must yield no edges, got %v", got)
	}
	if got := coMentionEdgesFor([]string{"Project/only"}); len(got) != 0 {
		t.Fatalf("one project must yield no edges, got %v", got)
	}
}

// TestMissingCoMentionEdges pins the upsert filter: an edge is planned only
// when the pair is absent in BOTH directions on the current documents
// (the derivation writes the canonical direction but never duplicates a
// pair that curation linked in the other direction).
func TestMissingCoMentionEdges(t *testing.T) {
	docs := []Project{
		parseProject(map[string]any{"@id": "Project/alpha", "name": "alpha",
			"co_mention": []any{"Project/beta"}}),
		parseProject(map[string]any{"@id": "Project/beta", "name": "beta",
			"co_mention": []any{"Project/gamma"}}),
		parseProject(map[string]any{"@id": "Project/gamma", "name": "gamma"}),
	}
	edges := []coMentionEdge{
		{"Project/alpha", "Project/beta"}, // exists (canonical direction) → skip
		{"Project/beta", "Project/gamma"}, // exists (canonical direction) → skip
		{"Project/alpha", "Project/gamma"},
	}
	got := missingCoMentionEdges(docs, edges)
	if len(got) != 1 || got[0] != (coMentionEdge{"Project/alpha", "Project/gamma"}) {
		t.Fatalf("only the absent pair must be planned, got %v", got)
	}

	// reverse-direction curation edge also suppresses the canonical write
	docs = []Project{
		parseProject(map[string]any{"@id": "Project/delta", "name": "delta",
			"co_mention": []any{"Project/epsilon"}}),
		parseProject(map[string]any{"@id": "Project/epsilon", "name": "epsilon"}),
	}
	got = missingCoMentionEdges(docs, []coMentionEdge{{"Project/epsilon", "Project/delta"}})
	if len(got) != 0 {
		t.Fatalf("an existing reverse-direction edge must suppress the write, got %v", got)
	}
}

// --- live: write-time derivation (the same command as the mention fan-out) --

// seedCoMentionCmdDB provisions a command-test DB with three projects
// (alpha-one, beta-two, gamma-three) via session starts, so CmdLog/CmdKnow
// hit real Project nodes with the canonical schema.
func seedCoMentionCmdDB(t *testing.T) {
	t.Helper()
	setupCmdDB(t)
	for _, p := range []string{"Alpha One", "Beta Two", "Gamma Three"} {
		if err := CmdSession([]string{"start", "--actor", "hermes", "--project", p}); err != nil {
			t.Fatal(err)
		}
	}
}

// coMentionOf reads one project's current co_mention set, sorted.
func coMentionOf(t *testing.T, id string) []string {
	t.Helper()
	doc, found, err := NewClient(LoadConfig()).GetOne(id)
	if err != nil || !found {
		t.Fatalf("get %s: found=%v err=%v", id, found, err)
	}
	got := idList(doc, "co_mention")
	sort.Strings(got)
	return got
}

// TestLogDerivesCoMentionEdges: an activity mentioning 2 projects yields the
// canonical pair edge; 3 projects yield 3 edges; 1 project and 0 projects
// yield none; re-mentioning the same pair stays a single edge (upsert, no
// duplicate).
func TestLogDerivesCoMentionEdges(t *testing.T) {
	seedCoMentionCmdDB(t)

	if err := CmdLog([]string{"--kind", "implement", "--summary", "bridge work",
		"--mentions", "Alpha One, Beta Two"}); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 1 || got[0] != "Project/beta-two" {
		t.Fatalf("2-project mention must derive exactly the canonical edge, got %v", got)
	}
	if got := coMentionOf(t, "Project/beta-two"); len(got) != 0 {
		t.Fatalf("the canonical edge lives on the smaller id only, got %v", got)
	}
	if got := coMentionOf(t, "Project/gamma-three"); len(got) != 0 {
		t.Fatalf("untouched project must gain no edge, got %v", got)
	}

	// 3 projects in one write → 3 canonical edges
	if err := CmdLog([]string{"--kind", "verify", "--summary", "ecosystem sweep",
		"--mentions", "Alpha One, Beta Two, Gamma Three"}); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 2 ||
		got[0] != "Project/beta-two" || got[1] != "Project/gamma-three" {
		t.Fatalf("3-project mention must add the two alpha pairs, got %v", got)
	}
	if got := coMentionOf(t, "Project/beta-two"); len(got) != 1 || got[0] != "Project/gamma-three" {
		t.Fatalf("3-project mention must add the beta↔gamma pair, got %v", got)
	}

	// 1 project → no derivation
	if err := CmdLog([]string{"--kind", "fix", "--summary", "solo",
		"--mentions", "Alpha One"}); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 2 {
		t.Fatalf("a single-project mention must derive nothing, got %v", got)
	}

	// 0 projects (plain concept) → no derivation
	if err := CmdLog([]string{"--kind", "document", "--summary", "note",
		"--mentions", "sacct"}); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 2 {
		t.Fatalf("a non-project mention must derive nothing, got %v", got)
	}

	// upsert: re-mentioning an existing pair adds no second edge
	if err := CmdLog([]string{"--kind", "decide", "--summary", "again",
		"--mentions", "Alpha One, Beta Two"}); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 2 {
		t.Fatalf("re-mention must not duplicate the pair edge, got %v", got)
	}
}

// TestKnowDerivesCoMentionEdges: knowledge counts as a write — --about with
// 2 project labels derives the same pair edge.
func TestKnowDerivesCoMentionEdges(t *testing.T) {
	seedCoMentionCmdDB(t)

	if err := CmdKnow([]string{"the pilot and the core ship together", "--about", "Alpha One, Beta Two"}); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 1 || got[0] != "Project/beta-two" {
		t.Fatalf("knowledge --about 2 projects must derive the pair edge, got %v", got)
	}
}

// TestLinkCoMentionWhitelist: co_mention joins the predicate whitelist as a
// Set — curatable post-hoc via the single ApplyLink implementation, with
// Set dedupe (already_linked) on the duplicate.
func TestLinkCoMentionWhitelist(t *testing.T) {
	seedCoMentionCmdDB(t)
	c := NewClient(LoadConfig())

	res, err := ApplyLink(c, "Project/alpha-one", "co_mention", "Project/gamma-three", "gate")
	if err != nil || res != "linked" {
		t.Fatalf("co_mention link: res=%q err=%v", res, err)
	}
	res, err = ApplyLink(c, "Project/alpha-one", "co_mention", "Project/gamma-three", "gate")
	if err != nil || res != "already_linked" {
		t.Fatalf("duplicate co_mention link must be already_linked: res=%q err=%v", res, err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 1 {
		t.Fatalf("duplicate link must not append a second edge, got %v", got)
	}
}

// --- live: /graph returns the new edges -------------------------------------

// TestGraphCoMentionEdges: the /graph read (the Desktop API payload) carries
// the derived edges as links with rel=co_mention, so the client renders
// them by type.
func TestGraphCoMentionEdges(t *testing.T) {
	seedCoMentionCmdDB(t)
	if err := CmdLog([]string{"--kind", "implement", "--summary", "bridge work",
		"--mentions", "Alpha One, Beta Two"}); err != nil {
		t.Fatal(err)
	}

	g, err := FetchGraph(NewClient(LoadConfig()), GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range g.Links {
		if l.Rel == "co_mention" && l.Source == "Project/alpha-one" && l.Target == "Project/beta-two" {
			found = true
		}
	}
	if !found {
		t.Fatalf("graph must carry the derived co_mention link, links=%v", g.Links)
	}
}

// --- live: the historical backfill -------------------------------------------

// seedBackfillDB provisions a DB carrying PRE-FEATURE data: an activity and
// a knowledge item that mention project-named concepts with no derived
// edges (the pre-derivation writer shape, posted directly).
func seedBackfillDB(t *testing.T) *Client {
	t.Helper()
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	seed := []map[string]any{
		{"@type": "Project", "@id": "Project/alpha-one", "name": "Alpha One", "started_at": nowUTC()},
		{"@type": "Project", "@id": "Project/beta-two", "name": "Beta Two", "started_at": nowUTC()},
		{"@type": "Concept", "@id": "Concept/alpha-one", "label": "Alpha One"},
		{"@type": "Concept", "@id": "Concept/beta-two", "label": "Beta Two"},
		{"@type": "Concept", "@id": "Concept/solo", "label": "solo"},
		{"@type": "Actor", "@id": "Actor/seed", "name": "seed", "actor_type": "agent"},
		{"@type": "Session", "@id": "Session/bf", "actor": "Actor/seed", "started_at": nowUTC()},
		// the historical write: mentions BOTH projects — the co-mention
		// signal, in the old writer shape (no co_mention edge).
		{"@type": "Activity", "@id": "Activity/bf", "kind": "implement",
			"summary": "historical bridge work", "at": nowUTC(), "session": "Session/bf",
			"mentions": []string{"Concept/alpha-one", "Concept/beta-two"},
			"produced": []string{}, "actors": []string{"Actor/seed"}},
		{"@type": "Knowledge", "@id": "Knowledge/bf", "statement": "bridged",
			"at": nowUTC(), "about": []string{"Concept/alpha-one", "Concept/beta-two"}},
		// a one-project mention: must NOT derive anything
		{"@type": "Activity", "@id": "Activity/bf-solo", "kind": "fix",
			"summary": "solo work", "at": nowUTC(), "session": "Session/bf",
			"mentions": []string{"Concept/solo"}, "produced": []string{},
			"actors": []string{"Actor/seed"}},
	}
	if _, err := c.Post(seed, "seed", "historical corpus", false); err != nil {
		t.Fatal(err)
	}
	return c
}

// commitCountOf returns the current commit count (the log head depth).
func commitCountOf(t *testing.T, c *Client) int {
	t.Helper()
	commits, err := c.Log(1000)
	if err != nil {
		t.Fatal(err)
	}
	return len(commits)
}

// TestBackfillComentionsIdempotent: the backfill derives the historical
// co-mention edges, a second run is a NO-OP (no new edge, no new commit),
// and --dry-run writes nothing.
func TestBackfillComentionsIdempotent(t *testing.T) {
	c := seedBackfillDB(t)

	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 0 {
		t.Fatalf("seed must carry no co_mention edges, got %v", got)
	}

	// dry-run: reports the pair, writes nothing
	before := commitCountOf(t, c)
	if err := CmdBackfillComentions([]string{"--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 0 {
		t.Fatalf("dry-run must write nothing, got co_mention=%v", got)
	}
	if after := commitCountOf(t, c); after != before {
		t.Fatalf("dry-run must land no commit: before=%d after=%d", before, after)
	}

	// apply: derives exactly the one historical pair (activity + knowledge
	// mention the same pair; the solo activity derives nothing)
	if err := CmdBackfillComentions(nil); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 1 || got[0] != "Project/beta-two" {
		t.Fatalf("backfill must derive the canonical pair edge, got %v", got)
	}
	afterApply := commitCountOf(t, c)

	// second run: no-op — no new edge, no new commit
	if err := CmdBackfillComentions(nil); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 1 {
		t.Fatalf("second backfill run must not add edges, got %v", got)
	}
	if got := commitCountOf(t, c); got != afterApply {
		t.Fatalf("second backfill run must land no commit: after-apply=%d now=%d", afterApply, got)
	}
}

// TestBackfillComentionsLateProject: a historical mention of a project that
// did NOT exist at write time is caught once the project exists — the
// backfill is RE-RUNNABLE, exactly the window the write-time derivation
// cannot close.
func TestBackfillComentionsLateProject(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	seed := []map[string]any{
		{"@type": "Project", "@id": "Project/alpha-one", "name": "Alpha One", "started_at": nowUTC()},
		{"@type": "Concept", "@id": "Concept/alpha-one", "label": "Alpha One"},
		// the mention of a project-to-be: no Project/late-proj yet
		{"@type": "Concept", "@id": "Concept/late-proj", "label": "late proj"},
		{"@type": "Actor", "@id": "Actor/seed", "name": "seed", "actor_type": "agent"},
		{"@type": "Session", "@id": "Session/bf", "actor": "Actor/seed", "started_at": nowUTC()},
		{"@type": "Activity", "@id": "Activity/bf", "kind": "implement",
			"summary": "ahead of its project", "at": nowUTC(), "session": "Session/bf",
			"mentions": []string{"Concept/alpha-one", "Concept/late-proj"},
			"produced": []string{}, "actors": []string{"Actor/seed"}},
	}
	if _, err := c.Post(seed, "seed", "historical corpus", false); err != nil {
		t.Fatal(err)
	}

	// first run: only alpha-one exists as a project → no pair possible
	if err := CmdBackfillComentions(nil); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 0 {
		t.Fatalf("no pair derivable while the second project is absent, got %v", got)
	}

	// the project appears later (session start — the real creation path)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Late Proj"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdBackfillComentions(nil); err != nil {
		t.Fatal(err)
	}
	if got := coMentionOf(t, "Project/alpha-one"); len(got) != 1 || got[0] != "Project/late-proj" {
		t.Fatalf("re-run must catch the late project's pair, got %v", got)
	}
}

// TestBackfillComentionsSchemaGate: on a database whose schema lacks
// Project.co_mention the backfill refuses with the migrate instruction —
// the AddTriple would fail the server-side schema check.
func TestBackfillComentionsSchemaGate(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())

	// strip the property from the live schema: PUT the Project class doc
	// without co_mention (the pre-004 shape)
	schema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	var stale []map[string]any
	for _, d := range schema {
		if typeOf(d) == "Class" && idOf(d) == "Project" {
			d2 := map[string]any{}
			for k, v := range d {
				if k != "co_mention" {
					d2[k] = v
				}
			}
			stale = append(stale, d2)
		}
	}
	if len(stale) == 0 {
		t.Fatal("Project class not found in schema")
	}
	if err := c.putSchemaClassDocs(stale, "test: strip co_mention"); err != nil {
		t.Fatal(err)
	}

	err = CmdBackfillComentions(nil)
	if err == nil {
		t.Fatal("backfill must refuse on a schema without Project.co_mention")
	}
	if !strings.Contains(err.Error(), "migrate 004") {
		t.Fatalf("refusal must point at aglog migrate 004, got: %v", err)
	}
}

// --- live: migration 004 ------------------------------------------------------

// TestMigration004ProjectCoMentionSchema: the legacy-schema database
// migrated through the registry ends with Project.co_mention Set<Project>
// (init ≡ migrate-to-head), the native op is state-checked (re-apply is a
// no-op, not an error), and the migration record exists.
func TestMigration004ProjectCoMentionSchema(t *testing.T) {
	db := fmt.Sprintf("aglog_m004_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", db)
	c := NewClient(LoadConfig())
	_ = c.DeleteDB()
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := c.CreateDB("legacy", "m004 source"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}

	for _, m := range migrations {
		if err := m.Apply(c); err != nil {
			t.Fatalf("migrate %s: %v", m.ID, err)
		}
	}

	schema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range schema {
		if typeOf(d) == "Class" && idOf(d) == "Project" {
			cm, ok := d["co_mention"]
			if !ok {
				t.Fatalf("migrated Project class must carry co_mention: %v", d)
			}
			m, _ := cm.(map[string]any)
			if m["@type"] != "Set" || m["@class"] != "Project" {
				t.Fatalf("co_mention must be Set<Project>, got %v", cm)
			}
		}
	}
	applied, err := AppliedMigrations(c)
	if err != nil {
		t.Fatal(err)
	}
	if !applied["004"] {
		t.Fatal("migration 004 record missing after apply")
	}

	// state-checked re-apply: the op is skipped, the record write is a
	// no-op — no error (the multi-commit resume rule).
	if err := migrationByIDApply("004", c); err != nil {
		t.Fatalf("re-apply of landed 004 must be a no-op, got: %v", err)
	}
}

// migrationByIDApply applies one registry entry by id (test helper).
func migrationByIDApply(id string, c *Client) error {
	m, ok := migrationByID(id)
	if !ok {
		return errors.New("unknown migration " + id)
	}
	return m.Apply(c)
}

// TestBackfillAfterMigrate004EndToEnd: the full live sequence the parent
// runs — legacy DB, registry-migrated to head, historical co-mentions
// backfilled — lands the edges /graph serves.
func TestBackfillAfterMigrate004EndToEnd(t *testing.T) {
	db := fmt.Sprintf("aglog_m004_e2e_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", db)
	c := NewClient(LoadConfig())
	_ = c.DeleteDB()
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := c.CreateDB("legacy", "m004 e2e"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if err := m.Apply(c); err != nil {
			t.Fatalf("migrate %s: %v", m.ID, err)
		}
	}
	// historical data in the post-migration schema (mentions, no edges)
	seed := []map[string]any{
		{"@type": "Project", "@id": "Project/aglog", "name": "aglog", "started_at": nowUTC()},
		{"@type": "Project", "@id": "Project/aglog-apple", "name": "aglog-apple", "started_at": nowUTC()},
		{"@type": "Concept", "@id": "Concept/aglog", "label": "aglog"},
		{"@type": "Concept", "@id": "Concept/aglog-apple", "label": "aglog-apple"},
		{"@type": "Actor", "@id": "Actor/hermes", "name": "hermes", "actor_type": "agent"},
		{"@type": "Session", "@id": "Session/e2e", "actor": "Actor/hermes", "started_at": nowUTC()},
		{"@type": "Activity", "@id": "Activity/e2e", "kind": "implement",
			"summary": "log and apple work", "at": nowUTC(), "session": "Session/e2e",
			"mentions": []string{"Concept/aglog", "Concept/aglog-apple"},
			"produced": []string{}, "actors": []string{"Actor/hermes"}},
	}
	if _, err := c.Post(seed, "seed", "historical corpus", false); err != nil {
		t.Fatal(err)
	}

	if err := CmdBackfillComentions(nil); err != nil {
		t.Fatal(err)
	}
	g, err := FetchGraph(c, GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range g.Links {
		if l.Rel == "co_mention" && l.Source == "Project/aglog" && l.Target == "Project/aglog-apple" {
			found = true
		}
	}
	if !found {
		t.Fatalf("/graph must serve the backfilled edge, links=%v", g.Links)
	}
}
