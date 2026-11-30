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
