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
