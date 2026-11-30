package internal

import (
	"strings"
	"testing"
)

// setupCmdDB is the Phase 2 test convention: ping the live server, point
// AGLOG_DB at the throwaway command-test DB, recreate it via CmdInit, and
// run commands from a temp cwd (data accumulates within a run — use unique
// project/concept names per test).
func setupCmdDB(t *testing.T) {
	t.Helper()
	c := NewClient(LoadConfig())
	if !c.Ping() {
		t.Skipf("TerminusDB not reachable at %s — start it: docker compose up -d", c.cfg.URL)
	}
	t.Setenv("AGLOG_DB", "aglog_cmd_test")
	// Rebuild the client AFTER the env override: the first one points at the
	// real default DB, so deleting with it would destroy admin/agentlog.
	c = NewClient(LoadConfig())
	_ = c.DeleteDB()
	if err := CmdInit(nil); err != nil {
		t.Fatalf("CmdInit: %v", err)
	}
	chdirTemp(t)
}

func TestSessionStartEnd(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--agent", "hermes", "--project", "Xdmod Portal", "--summary", "test run"}); err != nil {
		t.Fatal(err)
	}
	st, found, err := ReadState()
	if err != nil || !found {
		t.Fatalf("state not written: %v %v", found, err)
	}
	if !strings.HasPrefix(st.SessionID, "Session/") || st.Agent != "hermes" || st.ProjectID != "Project/xdmod-portal" {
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
	if err := CmdSession([]string{"start", "--agent", "hermes"}); err == nil {
		t.Fatal("expected error for missing --project")
	}
}

func TestLogCommand(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--agent", "hermes", "--project", "Slurm Stats"}); err != nil {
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
	if err := CmdSession([]string{"start", "--agent", "hermes", "--project", "Cert Manager"}); err != nil {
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
	if err := CmdSession([]string{"start", "--agent", "hermes", "--project", "Link Test"}); err != nil {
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
	_ = CmdSession([]string{"start", "--agent", "hermes", "--project", "Scope One"})
	_ = CmdLog([]string{"--kind", "implement", "--summary", "in scope one"})
	_ = CmdSession([]string{"start", "--agent", "hermes", "--project", "Scope Two"})
	_ = CmdLog([]string{"--kind", "fix", "--summary", "in scope two"})

	d, err := CollectWorkstream(NewClient(LoadConfig()), "Project/scope-one", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Sessions) != 1 || len(d.Activities) != 1 {
		t.Fatalf("scoping leaked across projects: %+v", d)
	}
	if d.Activities[0].Summary() != "in scope one" {
		t.Fatalf("wrong activity: %+v", d.Activities[0])
	}
	if _, err := CollectWorkstream(NewClient(LoadConfig()), "Project/missing", 0); err == nil {
		t.Fatal("expected not-found error")
	}
}
