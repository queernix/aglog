package internal

// Replay-tool tests (plan Task 18i — history compaction). The replay must
// reconstruct a source database's instance graph into a FRESH target with
// ONE commit per logical event: same doc set (ids preserved, data fields
// verbatim), commit count == logical events + init commits, and the
// event-phase log purely logical messages in event order (zero
// ensure-family noise). All tests run against throwaway DBs only.

import (
	"io"
	"reflect"
	"strings"
	"testing"
)

// replayFixture builds a throwaway SOURCE database in the PRE-18h write
// shape: every document of an event landed as its own commit
// (ensure-family noise), so the source log is fat with per-doc commits
// the replay must collapse. Logical events: session start, session end,
// activity A1 (concepts + commit artifact), activity A2 (backward
// related_to/part_of), knowledge (about + discovered_in).
func replayFixture(t *testing.T) *Client {
	t.Helper()
	c := testClient(t)
	if err := c.CreateDB("aglog replay fixture", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	if err := SeedMigrationRecords(c); err != nil {
		t.Fatal(err)
	}
	if err := EnsureAglogQuery(c, ReviewQueryName, ReviewQueryVersion, ReviewQueryJSON()); err != nil {
		t.Fatal(err)
	}
	post := func(doc map[string]any, author, message string) string {
		t.Helper()
		ids, err := c.Post([]map[string]any{doc}, author, message, false)
		if err != nil {
			t.Fatalf("fixture post (%s): %v", message, err)
		}
		return ids[0]
	}

	// Event: session start — pre-18h fan-out (4 separate commits).
	post(map[string]any{"@type": "Actor", "@id": "Actor/hermes",
		"name": "hermes", "actor_type": "agent"}, "aglog", "ensure actor hermes")
	post(map[string]any{"@type": "Project", "@id": "Project/compact-fixture",
		"name": "Compact Fixture", "started_at": nowUTC()}, "aglog", "ensure project Compact Fixture")
	if _, err := EnsureRepository(c, "compact-fixture-repo", "https://example.com/aglog.git", "/tmp/aglog"); err != nil {
		t.Fatal(err)
	}
	s1 := post(map[string]any{
		"@type": "Session", "actor": "Actor/hermes", "project": "Project/compact-fixture",
		"repository": "Repository/compact-fixture-repo", "started_at": nowUTC(),
		"cwd": "/tmp/aglog", "summary": "compact fixture session",
		"model": "test-model", "provider": "test-provider",
	}, "hermes", "session start: Compact Fixture")

	// Event: session end (wholesale Replace — the pre/post-18h shape).
	sdoc, found, err := c.GetOne(s1)
	if err != nil || !found {
		t.Fatalf("fixture session: found=%v err=%v", found, err)
	}
	sdoc["ended_at"] = nowUTC()
	if err := c.Replace(sdoc, "hermes", "session end"); err != nil {
		t.Fatal(err)
	}

	// Event: activity A1 — 2 concepts + 1 commit artifact + the activity.
	for _, label := range []string{"Comp Alpha", "Comp Beta"} {
		if _, err := EnsureConcept(c, label); err != nil {
			t.Fatal(err)
		}
	}
	artID := ArtifactID("tools/compact/main.go")
	post(map[string]any{
		"@type": "Artifact", "@id": artID, "locator": "tools/compact/main.go",
		"kind": "code", "at": nowUTC(), "commit": "a1b2c3d",
		"repository": "Repository/compact-fixture-repo",
	}, "aglog", "ensure artifact tools/compact/main.go")
	a1 := post(map[string]any{
		"@type": "Activity", "kind": "implement",
		"summary": "fan-out writer noise becomes one commit", "detail": "pre-18h shape",
		"at": nowUTC(), "session": s1,
		"mentions": []string{"Concept/comp-alpha", "Concept/comp-beta"},
		"produced": []string{artID},
		"actors":   []string{"Actor/hermes"},
		"outcome":  "ok",
	}, "hermes", "implement: fan-out writer noise becomes one commit")

	// Event: activity A2 — related_to/part_of point BACKWARD (A1 first).
	a2 := post(map[string]any{
		"@type": "Activity", "kind": "verify",
		"summary": "replay preserves the event order",
		"at":      nowUTC(), "session": s1, "mentions": []string{"Concept/comp-beta"},
		"related_to": []string{a1}, "part_of": a1,
		"actors": []string{"Actor/hermes"}, "outcome": "ok",
	}, "hermes", "verify: replay preserves the event order")

	// Event: knowledge discovered in A2.
	post(map[string]any{
		"@type": "Knowledge", "statement": "TerminusDB commits are immutable delta layers",
		"at": nowUTC(), "about": []string{"Concept/comp-alpha"}, "discovered_in": a2,
	}, "hermes", "know: TerminusDB commits are immutable delta layers")
	return c
}

// replayWantMessages is the exact logical-message sequence the replay must
// land for the fixture (oldest first) — the go-forward writer's shape.
var replayWantMessages = []string{
	"session start: Compact Fixture",
	"session end",
	"implement: fan-out writer noise becomes one commit",
	"verify: replay preserves the event order",
	"know: TerminusDB commits are immutable delta layers",
}

// TestReplayRebuildsCommitShape is the Task 18i gate suite against a
// fixture: instance-dump equality, commit count == logical events + init,
// logical-only messages in event order, ids preserved.
func TestReplayRebuildsCommitShape(t *testing.T) {
	src := replayFixture(t)
	tgt := testClient(t) // fresh name, NOT created — Replay inits it

	plan, err := PlanReplay(src)
	if err != nil {
		t.Fatal(err)
	}
	// Plan sanity: 4 event documents (the session counts its end as a
	// second commit), 5 projected event commits, no forward references,
	// nothing unreachable, all authors data-derived.
	if len(plan.Events) != 4 {
		t.Fatalf("plan has %d events, want 4 (session, 2 activities, knowledge)", len(plan.Events))
	}
	if plan.ProjectedEventCommits() != 5 {
		t.Fatalf("plan projects %d event commits, want 5", plan.ProjectedEventCommits())
	}
	if len(plan.Deferred) != 0 {
		t.Fatalf("fixture has no forward references, plan defers %v", plan.Deferred)
	}
	if len(plan.Unhandled) != 0 {
		t.Fatalf("fixture documents are all event-reachable, unhandled: %v", plan.Unhandled)
	}
	for _, ev := range plan.Events {
		if ev.Author != "hermes" {
			t.Fatalf("event %s author = %q, want the session actor hermes", ev.ID, ev.Author)
		}
	}

	stats, err := Replay(src, tgt, plan, io.Discard)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}

	// Gate: instance-dump equality — every document, canonical JSON keyed
	// by @id (sorted keys, sorted Set arrays), source vs target.
	if len(stats.Verification) != 0 {
		t.Fatalf("instance dumps differ:\n%s", strings.Join(stats.Verification, "\n"))
	}
	diffs, err := DumpDiff(src, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 0 {
		t.Fatalf("independent dump diff: %v", diffs)
	}
	// The event docs' ids are preserved EXACTLY (never re-minted).
	for _, ev := range plan.Events {
		if _, found, gerr := tgt.GetOne(ev.ID); gerr != nil || !found {
			t.Fatalf("event doc %s not preserved in target (found=%v)", ev.ID, found)
		}
	}

	// Gate: commit count == logical events + init commits (the source's
	// 14-commit fan-out collapses to 5 + init).
	if stats.EventCommits != 5 {
		t.Fatalf("replay landed %d event commits, want 5 logical events", stats.EventCommits)
	}
	entries := commitLog(t, tgt) // newest first
	if len(entries) != stats.InitCommits+stats.EventCommits {
		t.Fatalf("target has %d commits, want init %d + events %d",
			len(entries), stats.InitCommits, stats.EventCommits)
	}

	// Gate: the event phase carries ONLY logical messages, in event
	// order, authored by the session's actor — zero ensure-family.
	oldest := make([]commitEntry, len(entries))
	for i, e := range entries {
		oldest[len(entries)-1-i] = e
	}
	eventPhase := oldest[stats.InitCommits:]
	got := make([]string, len(eventPhase))
	for i, e := range eventPhase {
		got[i] = e.Message
		if e.Author != "hermes" {
			t.Fatalf("event-phase commit %d author = %q, want hermes", i, e.Author)
		}
		for _, prefix := range []string{"ensure ", "attach ", "pin ", "migration record"} {
			if strings.HasPrefix(e.Message, prefix) {
				t.Fatalf("event-phase commit %d carries ensure-family message %q", i, e.Message)
			}
		}
	}
	if !reflect.DeepEqual(got, replayWantMessages) {
		t.Fatalf("event-phase messages = %v\nwant %v", got, replayWantMessages)
	}
}

// TestReplayDefersForwardReferences covers the one ordering hazard id
// order cannot solve: an event-to-event edge pointing FORWARD (gained
// post-hoc via aglog link). The replay must strip it from the event's
// payload, land it as a link commit after the event phase (the current
// writer's link shape), and still end byte-equal to the source.
func TestReplayDefersForwardReferences(t *testing.T) {
	src := replayFixture(t)
	plan, err := PlanReplay(src)
	if err != nil {
		t.Fatal(err)
	}
	a1, a2 := plan.Events[1].ID, plan.Events[2].ID
	// A1 (earlier id) gains related_to → A2 (later id): a forward edge.
	if _, err := ApplyLink(src, a1, "related_to", a2, "hermes"); err != nil {
		t.Fatal(err)
	}
	plan, err = PlanReplay(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Deferred) != 1 {
		t.Fatalf("plan defers %d links, want 1 (A1→A2 related_to)", len(plan.Deferred))
	}
	dl := plan.Deferred[0]
	if dl.Subject != a1 || dl.Pred != "related_to" || dl.Object != a2 || !dl.Set {
		t.Fatalf("deferred link = %+v, want %s related_to %s (set)", dl, a1, a2)
	}

	tgt := testClient(t)
	stats, err := Replay(src, tgt, plan, io.Discard)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(stats.Verification) != 0 {
		t.Fatalf("instance dumps differ:\n%s", strings.Join(stats.Verification, "\n"))
	}
	if stats.DeferredLinks != 1 {
		t.Fatalf("replay landed %d deferred link commits, want 1", stats.DeferredLinks)
	}
	// The forward edge exists in the target with the source's value.
	a1doc, found, err := tgt.GetOne(a1)
	if err != nil || !found {
		t.Fatalf("A1 missing in target: %v", err)
	}
	if got := idList(a1doc, "related_to"); !reflect.DeepEqual(got, []string{a2}) {
		t.Fatalf("A1 related_to = %v, want [%s]", got, a2)
	}
	// The link commit is the current writer's shape (ApplyLink's message).
	entries := commitLog(t, tgt) // newest first
	want := "link " + a1 + " related_to " + a2
	if entries[0].Message != want || entries[0].Author != "hermes" {
		t.Fatalf("newest commit = %q/%q, want %q/hermes", entries[0].Message, entries[0].Author, want)
	}
	if len(entries) != stats.InitCommits+stats.EventCommits+stats.DeferredLinks {
		t.Fatalf("target has %d commits, want init %d + events %d + links %d",
			len(entries), stats.InitCommits, stats.EventCommits, stats.DeferredLinks)
	}
}

// TestReplayEndedSessionForwardParent is the LIVE corpus shape that broke
// the first live rehearsal (event 57/113): the implementation session's
// parent points at the planning session, but the implementation session
// id sorts BEFORE the planning session id (minted first by the backfill)
// — an ENDED session whose parent references a LATER-id session. The
// start flush strips the parent (deferred); the session-end Replace must
// strip it TOO — re-sending the original doc would dangle the edge
// against a target where the planning session does not exist yet — and
// the parent edge lands as a post-phase link commit.
func TestReplayEndedSessionForwardParent(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog replay fixture", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	post := func(doc map[string]any, author, message string) string {
		t.Helper()
		ids, err := c.Post([]map[string]any{doc}, author, message, false)
		if err != nil {
			t.Fatalf("fixture post (%s): %v", message, err)
		}
		return ids[0]
	}
	post(map[string]any{"@type": "Actor", "@id": "Actor/hermes",
		"name": "hermes", "actor_type": "agent"}, "aglog", "ensure actor hermes")
	if _, err := EnsureProject(c, "Parented", ""); err != nil {
		t.Fatal(err)
	}
	session := func(summary string) string {
		return post(map[string]any{"@type": "Session", "actor": "Actor/hermes",
			"project": "Project/parented", "started_at": nowUTC(),
			"summary": summary}, "hermes", "session start: Parented")
	}
	// A is minted FIRST → its UuidV7 id sorts BEFORE B's.
	a := session("implementation session")
	b := session("planning session")
	// A gains parent → B: a FORWARD edge (the live backfill shape).
	if _, err := ApplyLink(c, a, "parent", b, "hermes"); err != nil {
		t.Fatal(err)
	}
	// End A — the writer's wholesale-Replace shape.
	adoc, found, err := c.GetOne(a)
	if err != nil || !found {
		t.Fatalf("session A: found=%v err=%v", found, err)
	}
	adoc["ended_at"] = nowUTC()
	if err := c.Replace(adoc, "hermes", "session end"); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanReplay(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Events) != 2 || !plan.Events[0].SessionEnd {
		t.Fatalf("plan events wrong (want ended session A first): %+v", plan.Events)
	}
	if len(plan.Deferred) != 1 || plan.Deferred[0].Subject != a ||
		plan.Deferred[0].Pred != "parent" || plan.Deferred[0].Object != b || plan.Deferred[0].Set {
		t.Fatalf("deferred links = %+v, want %s --parent--> %s (single-valued)", plan.Deferred, a, b)
	}

	tgt := testClient(t)
	stats, err := Replay(c, tgt, plan, io.Discard)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(stats.Verification) != 0 {
		t.Fatalf("instance dumps differ:\n%s", strings.Join(stats.Verification, "\n"))
	}
	if stats.EventCommits != 3 || stats.DeferredLinks != 1 {
		t.Fatalf("stats = %+v, want 3 event commits (A start+end, B start) + 1 deferred link", stats)
	}
	// The parent edge exists in the target with the source's value.
	tdoc, found, err := tgt.GetOne(a)
	if err != nil || !found {
		t.Fatalf("session A missing in target: %v", err)
	}
	if got := str(tdoc, "parent"); got != b {
		t.Fatalf("A.parent = %q, want %q", got, b)
	}
	// The edge landed as the post-phase link commit (the newest commit).
	entries := commitLog(t, tgt)
	want := "link " + a + " parent " + b
	if entries[0].Message != want || entries[0].Author != "hermes" {
		t.Fatalf("newest commit = %q/%q, want %q/hermes", entries[0].Message, entries[0].Author, want)
	}
}

// TestReplayRefusesExistingTarget: the replay is idempotent-unsafe by
// construction — a non-fresh target must be refused, never merged into.
func TestReplayRefusesExistingTarget(t *testing.T) {
	src := replayFixture(t)
	tgt := testClient(t)
	if err := tgt.CreateDB("occupied", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if _, err := Replay(src, tgt, nil, io.Discard); err == nil {
		t.Fatal("replay into an existing target must fail")
	} else if !strings.Contains(err.Error(), "exists") {
		t.Fatalf("error should say the target exists: %v", err)
	}
}

// TestPlanReplayIsReadOnly pins the --report contract: planning reads the
// source and writes nothing.
func TestPlanReplayIsReadOnly(t *testing.T) {
	src := replayFixture(t)
	before := len(commitLog(t, src))
	plan, err := PlanReplay(src)
	if err != nil {
		t.Fatal(err)
	}
	if after := len(commitLog(t, src)); before != after {
		t.Fatalf("PlanReplay wrote to the source: %d commits before, %d after", before, after)
	}
	if plan.ProjectedEventCommits() != 5 {
		t.Fatalf("plan projects %d event commits, want 5", plan.ProjectedEventCommits())
	}
	if plan.DocCounts["Activity"] != 2 || plan.DocCounts["Session"] != 1 ||
		plan.DocCounts["Knowledge"] != 1 || plan.DocCounts["Concept"] != 2 {
		t.Fatalf("doc counts wrong: %v", plan.DocCounts)
	}
}

// TestReplayCarriesNameEntries pins the names-history replay (migration
// 005): a project's names references ride the event's commit as ordinary
// referenced documents (refDocRefFields), verbatim, so the replay's
// instance-dump equality gate covers the identity history too.
func TestReplayCarriesNameEntries(t *testing.T) {
	src := testClient(t)
	if err := src.CreateDB("aglog replay names", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := src.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Post([]map[string]any{
		{"@type": "Actor", "@id": "Actor/hermes", "name": "hermes", "actor_type": "agent"},
		{"@type": "NameEntry", "@id": "NameEntry/n1", "name": "Old Label",
			"valid_from": "2026-11-01T00:00:00Z", "valid_to": "2026-12-01T00:00:00Z"},
		{"@type": "Project", "@id": "Project/names-replay", "name": "Names Replay",
			"started_at": "2026-11-01T00:00:00Z", "names": []any{"NameEntry/n1"}},
		{"@type": "Session", "@id": "Session/s1", "actor": "Actor/hermes",
			"project": "Project/names-replay", "started_at": "2026-12-01T00:00:00Z"},
	}, "tester", "seed", false); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanReplay(src)
	if err != nil {
		t.Fatal(err)
	}
	if plan.DocCounts["NameEntry"] != 1 {
		t.Fatalf("the plan must count the NameEntry document: %v", plan.DocCounts)
	}
	for _, id := range plan.Unhandled {
		if id == "NameEntry/n1" {
			t.Fatal("the NameEntry must be reachable (referenced by its project)")
		}
	}

	tgt := testClient(t)
	if _, err := Replay(src, tgt, plan, nil); err != nil {
		t.Fatal(err)
	}
	diffs, err := DumpDiff(src, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 0 {
		t.Fatalf("instance dumps must be equal (the names history replays verbatim): %v", diffs)
	}
	p, found, err := tgt.GetOne("Project/names-replay")
	if err != nil || !found {
		t.Fatalf("replayed project missing: %v %v", found, err)
	}
	if len(idList(p, "names")) != 1 || idList(p, "names")[0] != "NameEntry/n1" {
		t.Fatalf("replayed project must carry its names reference: %v", p)
	}
	e, found, _ := tgt.GetOne("NameEntry/n1")
	if !found || str(e, "name") != "Old Label" || str(e, "valid_to") != "2026-12-01T00:00:00Z" {
		t.Fatalf("replayed NameEntry must be verbatim: %v", e)
	}
}

// TestReplayCarriesMigration007References is the regression gate for the
// new reference edges: Activity.references and Knowledge.references must
// be walked by the plan, and Artifact.references/part_of must pull the
// multi-hop object closure into the replay batches. The source and target
// must end byte-equal (empty DumpDiff).
func TestReplayCarriesMigration007References(t *testing.T) {
	src := testClient(t)
	if err := src.CreateDB("aglog replay migration 007", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := src.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	post := func(doc map[string]any, message string) string {
		t.Helper()
		ids, err := src.Post([]map[string]any{doc}, "hermes", message, false)
		if err != nil {
			t.Fatalf("fixture post (%s): %v", message, err)
		}
		return ids[0]
	}

	post(map[string]any{"@type": "Actor", "@id": "Actor/hermes",
		"name": "hermes", "actor_type": "agent"}, "ensure actor")
	post(map[string]any{"@type": "Project", "@id": "Project/refs",
		"name": "Refs", "started_at": nowUTC()}, "ensure project")
	sessionID := post(map[string]any{
		"@type": "Session", "actor": "Actor/hermes", "project": "Project/refs",
		"started_at": nowUTC(), "summary": "migration-007 replay",
	}, "session start: Refs")

	// Object chain: A --references--> B --part_of--> C. K is reachable
	// ONLY through Knowledge.references (K --references--> A).
	aID := ArtifactID("arn:aws:ec2:us-east-1:123:instance/i-a")
	bID := ArtifactID("arn:aws:ec2:us-east-1:123:instance/i-b")
	cID := ArtifactID("arn:aws:iam::123:role/app")
	kID := ArtifactID("arn:aws:ec2:us-east-1:123:image/ami-k")
	post(map[string]any{"@type": "Artifact", "@id": cID,
		"locator": "arn:aws:iam::123:role/app", "kind": "aws:iam:role", "at": nowUTC()},
		"ensure artifact C")
	post(map[string]any{"@type": "Artifact", "@id": bID,
		"locator": "arn:aws:ec2:us-east-1:123:instance/i-b", "kind": "aws:ec2:instance",
		"part_of": cID, "at": nowUTC()}, "ensure artifact B")
	post(map[string]any{"@type": "Artifact", "@id": aID,
		"locator": "arn:aws:ec2:us-east-1:123:instance/i-a", "kind": "aws:ec2:instance",
		"references": []string{bID}, "at": nowUTC()}, "ensure artifact A")
	post(map[string]any{"@type": "Artifact", "@id": kID,
		"locator": "arn:aws:ec2:us-east-1:123:image/ami-k", "kind": "aws:ec2:image",
		"references": []string{aID}, "at": nowUTC()}, "ensure artifact K")

	activityID := post(map[string]any{
		"@type": "Activity", "kind": "implement", "summary": "references an external object",
		"at": nowUTC(), "session": sessionID,
		"mentions": []string{}, "produced": []string{}, "actors": []string{"Actor/hermes"},
		"references": []string{aID},
	}, "implement: references an external object")
	knowledgeID := post(map[string]any{
		"@type": "Knowledge", "statement": "the AMI is part of the object closure",
		"at": nowUTC(), "about": []string{}, "discovered_in": activityID,
		"references": []string{kID},
	}, "know: the AMI is part of the object closure")

	plan, err := PlanReplay(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Unhandled) != 0 {
		t.Fatalf("migration-007 reference documents must be reachable, unhandled: %v", plan.Unhandled)
	}
	if len(plan.Deferred) != 0 {
		t.Fatalf("artifact references are not event-to-event edges, deferred: %v", plan.Deferred)
	}

	tgt := testClient(t)
	stats, err := Replay(src, tgt, plan, io.Discard)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(stats.Verification) != 0 {
		t.Fatalf("instance dumps differ:\n%s", strings.Join(stats.Verification, "\n"))
	}
	diffs, err := DumpDiff(src, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 0 {
		t.Fatalf("independent dump diff: %v", diffs)
	}
	for _, id := range []string{aID, bID, cID, kID, activityID, knowledgeID} {
		if _, found, err := tgt.GetOne(id); err != nil || !found {
			t.Fatalf("replayed document %s missing (found=%v err=%v)", id, found, err)
		}
	}
}
