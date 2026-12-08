package internal

import (
	"fmt"
	"strings"
	"testing"
)

// setupCmdDB is the Phase 2 test convention: ping the live server, point
// AGLOG_DB at a throwaway command-test DB, recreate it via CmdInit, and run
// commands from a temp cwd (data accumulates within a run — use unique
// project/concept names per test). The DB name embeds full nanos (the
// testClient pattern): a fixed name collided live with a concurrently
// running sibling suite (DatabaseAlreadyExists / Unservable /
// DocumentIdAlreadyExists), so every run gets its own DB and drops it on
// cleanup.
func setupCmdDB(t *testing.T) {
	t.Helper()
	c := NewClient(LoadConfig())
	if !c.Ping() {
		t.Skipf("TerminusDB not reachable at %s — start it: docker compose up -d", c.cfg.URL)
	}
	t.Setenv("AGLOG_DB", fmt.Sprintf("aglog_cmd_test_%d", timeNowNanos()))
	// Rebuild the client AFTER the env override: the first one points at the
	// real default DB, so deleting with it would destroy admin/agentlog.
	c = NewClient(LoadConfig())
	_ = c.DeleteDB()
	// Register the cleanup drop BEFORE CmdInit: if CmdInit fails and the
	// test aborts, the throwaway DB must still be dropped — a cleanup
	// registered after CmdInit leaked the DB on every such failure
	// (21 leaked DBs were found in practice).
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := CmdInit(nil); err != nil {
		t.Fatalf("CmdInit: %v", err)
	}
	chdirTemp(t)
}

func TestSessionStartEnd(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Xdmod Portal", "--summary", "test run"}); err != nil {
		t.Fatal(err)
	}
	st, found, err := ReadState()
	if err != nil || !found {
		t.Fatalf("state not written: %v %v", found, err)
	}
	if !strings.HasPrefix(st.SessionID, "Session/") || st.Actor != "hermes" || st.ProjectID != "Project/xdmod-portal" {
		t.Fatalf("bad state: %+v", st)
	}
	if err := CmdSession([]string{"end"}); err != nil {
		t.Fatal(err)
	}
	sessions, err := NewClient(LoadConfig()).Sessions()
	if err != nil {
		t.Fatal(err)
	}
	stamped := false
	for _, s := range sessions {
		if s.ID() == st.SessionID {
			stamped = s.EndedAt() != ""
		}
	}
	if !stamped {
		t.Fatal("ended_at not stamped")
	}
	// missing flags must fail
	if err := CmdSession([]string{"start", "--actor", "hermes"}); err == nil {
		t.Fatal("expected error for missing --project")
	}
}

func TestEndedSessionGuardsLogAndKnow(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Ended Guard"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdSession([]string{"end"}); err != nil {
		t.Fatal(err)
	}
	// log must refuse to silently attach to the ended session
	err := CmdLog([]string{"--kind", "investigate", "--summary", "after end"})
	if err == nil || !strings.Contains(err.Error(), "aglog session start") {
		t.Fatalf("log after end: err=%v, want error pointing at aglog session start", err)
	}
	// know must refuse too
	err = CmdKnow([]string{"a lesson"})
	if err == nil || !strings.Contains(err.Error(), "aglog session start") {
		t.Fatalf("know after end: err=%v, want error pointing at aglog session start", err)
	}
	// nothing was silently recorded against the ended session
	acts, err := NewClient(LoadConfig()).Activities()
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 0 {
		t.Fatalf("ended session accumulated %d activities", len(acts))
	}
	// recovery: a fresh session start re-enables log
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Ended Guard Two"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "document", "--summary", "new session works"}); err != nil {
		t.Fatalf("log after fresh start: %v", err)
	}
}

func TestEnsureConceptKeepsOriginalLabel(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	id, err := EnsureConcept(c, "Machine Learning")
	if err != nil {
		t.Fatal(err)
	}
	if id != "Concept/machine-learning" {
		t.Fatalf("id = %q, want Concept/machine-learning (slug stays the @id)", id)
	}
	doc, found, err := c.GetOne(id)
	if err != nil || !found {
		t.Fatalf("concept missing: found=%v err=%v", found, err)
	}
	if got := str(doc, "label"); got != "Machine Learning" {
		t.Fatalf("label = %q, want the original text %q", got, "Machine Learning")
	}
	// dedupe still keys on the slug id — no vocabulary fork
	id2, err := EnsureConcept(c, "machine learning")
	if err != nil {
		t.Fatal(err)
	}
	if id2 != id {
		t.Fatalf("dedupe broken: %q vs %q", id2, id)
	}
}

func TestLogRejectsUnknownKind(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Kind Guard"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	before, err := c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	err = CmdLog([]string{"--kind", "bogus", "--summary", "should not record"})
	if err == nil {
		t.Fatal("expected unknown-kind error")
	}
	if !strings.Contains(err.Error(), "allowed") || !strings.Contains(err.Error(), "investigate") {
		t.Fatalf("error should list the allowed kinds: %v", err)
	}
	after, err := c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("unknown kind created a document: %d -> %d activities", len(before), len(after))
	}
	// every documented kind stays accepted
	for _, k := range []string{"decide", "document", "fix", "implement", "investigate", "verify"} {
		if err := CmdLog([]string{"--kind", k, "--summary", "ok " + k}); err != nil {
			t.Fatalf("valid kind %q rejected: %v", k, err)
		}
	}
}

// TestLogGuardsNormalizeBlankCSV pins the CLI guard/write parity with
// mcpLogTool: both reconciled guards consume splitCSV-normalized lists, so
// a blank-only --artifacts/--locator cannot satisfy (or trip) a guard while
// the write loop silently drops every entry.
func TestLogGuardsNormalizeBlankCSV(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Blank CSV Guards"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	activityCount := func() int {
		t.Helper()
		acts, err := c.Activities()
		if err != nil {
			t.Fatal(err)
		}
		return len(acts)
	}

	// --repo + blank-only --artifacts: normalization empties the list, so
	// the repo guard must reject BEFORE any write (no activity, no repo,
	// no empty-locator artifact).
	before := activityCount()
	err := CmdLog([]string{"--kind", "implement", "--summary", "repo blank artifacts",
		"--repo", "aglog", "--artifacts", " , "})
	if err == nil || !strings.Contains(err.Error(), "--repo requires") {
		t.Fatalf("--repo with blank --artifacts must error naming the requirement, got: %v", err)
	}
	if after := activityCount(); after != before {
		t.Fatalf("repo/blank-artifacts guard must not record an activity: %d -> %d", before, after)
	}
	if _, found, _ := c.GetOne("Repository/aglog"); found {
		t.Fatal("repo guard must run before the Repository write")
	}
	if arts, err := c.Artifacts(); err != nil || len(arts) != 0 {
		t.Fatalf("blank --artifacts must mint no artifacts: %v (err %v)", arts, err)
	}

	// --commit + blank-only --locator: the empty locator list must not trip
	// the commit-exclusivity guard, and no empty-locator artifact is written.
	if err := CmdLog([]string{"--kind", "verify", "--summary", "commit blank locator",
		"--commit", "abc1234", "--locator", " , "}); err != nil {
		t.Fatalf("--commit with a blank --locator must succeed: %v", err)
	}
	art, found, err := c.GetOne(ArtifactID("abc1234"))
	if err != nil || !found {
		t.Fatalf("commit artifact missing: found=%v err=%v", found, err)
	}
	if str(art, "locator") != "abc1234" || str(art, "commit") != "abc1234" {
		t.Fatalf("commit artifact must pin locator=commit=abc1234: %v", art)
	}
	if arts, err := c.Artifacts(); err != nil {
		t.Fatal(err)
	} else {
		for _, a := range arts {
			if a.Locator() == "" {
				t.Fatalf("blank --locator minted an empty-locator artifact: %v", a.Raw())
			}
		}
	}

	// --repo + blank-only --locator: same normalized repo guard, no write.
	before = activityCount()
	err = CmdLog([]string{"--kind", "fix", "--summary", "repo blank locator",
		"--repo", "aglog", "--locator", " , "})
	if err == nil || !strings.Contains(err.Error(), "--repo requires") {
		t.Fatalf("--repo with blank --locator must error naming the requirement, got: %v", err)
	}
	if after := activityCount(); after != before {
		t.Fatalf("repo/blank-locator guard must not record an activity: %d -> %d", before, after)
	}
}

func TestLogCommand(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Slurm Stats"}); err != nil {
		t.Fatal(err)
	}
	err := CmdLog([]string{"--kind", "investigate", "--summary", "read sacct docs",
		"--mentions", "sacct, Job Efficiency", "--artifacts", "/tmp/dump.csv"})
	if err != nil {
		t.Fatal(err)
	}
	st, _, _ := ReadState()
	if !strings.HasPrefix(st.LastActivityID, "Activity/") {
		t.Fatalf("last_activity_id not recorded: %+v", st)
	}
	// concepts were ensured with normalized labels
	c := NewClient(LoadConfig())
	if _, found, _ := c.GetOne("Concept/sacct"); !found {
		t.Fatal("Concept/sacct missing")
	}
	if _, found, _ := c.GetOne("Concept/job-efficiency"); !found {
		t.Fatal("Concept/job-efficiency missing (label normalization)")
	}
	if _, found, _ := c.GetOne(ArtifactID("/tmp/dump.csv")); !found {
		t.Fatal("Artifact missing")
	}
	acts, err := c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	var act Activity
	for _, a := range acts {
		if a.ID() == st.LastActivityID {
			act = a
		}
	}
	if act.Kind() != "investigate" || len(act.Mentions()) != 2 {
		t.Fatalf("bad activity doc: %+v", act)
	}
	// missing required flags
	if err := CmdLog([]string{"--kind", "verify"}); err == nil {
		t.Fatal("expected error for missing --summary")
	}
}

func TestKnowCommand(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Cert Manager"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "investigate", "--summary", "tested CEL validation"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ := ReadState()
	// know with --about and automatic discovered_in from state
	if err := CmdKnow([]string{"CEL `self` is scoped per-value", "--about", "cert-manager, approver-policy"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ = ReadState()
	kdocs, err := NewClient(LoadConfig()).KnowledgeDocs()
	if err != nil {
		t.Fatal(err)
	}
	if len(kdocs) != 1 {
		t.Fatalf("expected 1 knowledge, got %d", len(kdocs))
	}
	got := kdocs[0]
	if got.Statement() != "CEL `self` is scoped per-value" {
		t.Fatalf("bad statement: %q", got.Statement())
	}
	if got.DiscoveredIn() != st.LastActivityID || len(got.About()) != 2 {
		t.Fatalf("discovered_in/about not linked: %+v", got)
	}
}

func TestLinkCommand(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Link Test"}); err != nil {
		t.Fatal(err)
	}
	_ = CmdLog([]string{"--kind", "investigate", "--summary", "first"})
	_ = CmdLog([]string{"--kind", "fix", "--summary", "second"})
	st, _, _ := ReadState()
	c := NewClient(LoadConfig())
	acts, err := c.Activities()
	if err != nil || len(acts) != 2 {
		t.Fatalf("expected 2 activities, got %d (err %v)", len(acts), err)
	}
	other := acts[0].ID()
	if other == st.LastActivityID {
		other = acts[1].ID()
	}
	// Set append
	if err := CmdLink([]string{st.LastActivityID, "related_to", other}); err != nil {
		t.Fatal(err)
	}
	related := func() []string {
		as, _ := c.Activities()
		for _, a := range as {
			if a.ID() == st.LastActivityID {
				return a.RelatedTo()
			}
		}
		return nil
	}
	if rel := related(); len(rel) != 1 || rel[0] != other {
		t.Fatalf("related_to not linked: %v", rel)
	}
	// idempotent re-link
	if err := CmdLink([]string{st.LastActivityID, "related_to", other}); err != nil {
		t.Fatal(err)
	}
	if rel := related(); len(rel) != 1 {
		t.Fatalf("duplicate edge: %v", rel)
	}
	// unknown predicate rejected
	if err := CmdLink([]string{st.LastActivityID, "hates", other}); err == nil {
		t.Fatal("expected unknown-predicate error")
	}
}

func TestCollectWorkstream(t *testing.T) {
	setupCmdDB(t)
	_ = CmdSession([]string{"start", "--actor", "hermes", "--project", "Scope One"})
	_ = CmdLog([]string{"--kind", "implement", "--summary", "in scope one"})
	_ = CmdSession([]string{"start", "--actor", "hermes", "--project", "Scope Two"})
	_ = CmdLog([]string{"--kind", "fix", "--summary", "in scope two"})

	d, err := CollectWorkstream(NewClient(LoadConfig()), "Project/scope-one", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Sessions) != 1 || len(d.Activities) != 1 {
		t.Fatalf("scoping leaked across projects: %+v", d)
	}
	if d.Activities[0].Summary() != "in scope one" {
		t.Fatalf("wrong activity: %+v", d.Activities[0])
	}
	if _, err := CollectWorkstream(NewClient(LoadConfig()), "Project/missing", 0, ""); err == nil {
		t.Fatal("expected not-found error")
	}
}

// --- seed determinism (--seed: the fixture/acceptance path) ------------------

// TestLogSeedIdempotent: the same seed event logged twice — even from two
// DIFFERENT sessions — is ONE activity node (the deterministic id absorbs
// the duplicate; the first write wins). Runtime writes stay UuidV7-honest:
// the same event logged without --seed is a SECOND, distinct node.
func TestLogSeedIdempotent(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	logSeed := []string{"--kind", "implement", "--summary", "built the aglog CLI",
		"--mentions", "terminusdb, go", "--artifacts", "/tmp/aglog-accept/dummy.md", "--seed"}

	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Seed Idempotent"}); err != nil {
		t.Fatal(err)
	}
	id1, found, err := ReadState()
	if err != nil || !found {
		t.Fatal("state")
	}
	_ = id1
	// First seed write (capture the printed id via the state file).
	if err := CmdLog(logSeed); err != nil {
		t.Fatal(err)
	}
	st, _, _ := ReadState()
	first := st.LastActivityID
	if !strings.HasPrefix(first, "Activity/") {
		t.Fatalf("seed activity id: %q", first)
	}

	// Second seed write FROM A DIFFERENT SESSION: the same event identity
	// resolves to the SAME node — no duplicate is minted.
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Seed Idempotent"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog(logSeed); err != nil {
		t.Fatal(err)
	}
	st, _, _ = ReadState()
	if st.LastActivityID != first {
		t.Fatalf("the same seed event twice must be the same node: %q vs %q", first, st.LastActivityID)
	}
	acts, err := c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 1 {
		t.Fatalf("the seed path must not mint duplicates: %d activities", len(acts))
	}
	if acts[0].ID() != first {
		t.Fatalf("activity id mismatch: %q vs %q", acts[0].ID(), first)
	}

	// Runtime writes stay honest: the same event WITHOUT --seed is a real,
	// distinct second activity (two identical summaries at different times
	// are two real activities).
	if err := CmdLog([]string{"--kind", "implement", "--summary", "built the aglog CLI",
		"--mentions", "terminusdb, go", "--artifacts", "/tmp/aglog-accept/dummy.md"}); err != nil {
		t.Fatal(err)
	}
	acts, err = c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 2 {
		t.Fatalf("runtime writes must stay UuidV7 (one per write), got %d activities", len(acts))
	}
	if acts[1].ID() == first {
		t.Fatal("the runtime write must be a distinct node")
	}
}

// TestKnowSeedIdempotent: the --seed determinism for knowledge — the same
// lesson seeded twice is one Knowledge node.
func TestKnowSeedIdempotent(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	knowSeed := []string{"aglog test lesson", "--about", "terminusdb, go", "--seed"}

	if err := CmdKnow(knowSeed); err != nil {
		t.Fatal(err)
	}
	if err := CmdKnow(knowSeed); err != nil {
		t.Fatal(err)
	}
	docs, err := c.KnowledgeDocs()
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("the seed path must not mint duplicate knowledge: %d docs", len(docs))
	}
	if !strings.HasPrefix(docs[0].ID(), "Knowledge/") {
		t.Fatalf("seed knowledge id: %q", docs[0].ID())
	}
}
