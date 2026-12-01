package internal

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func chdirTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	return dir
}

func TestStateRoundTrip(t *testing.T) {
	chdirTemp(t)
	if _, found, err := ReadState(); err != nil || found {
		t.Fatalf("expected no state, found=%v err=%v", found, err)
	}
	st := State{SessionID: "Session/0198ab", Actor: "hermes", Project: "xdmod", ProjectID: "Project/xdmod"}
	if err := WriteState(st); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(".", StateFile)); err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	got, found, err := ReadState()
	if err != nil || !found || got.SessionID != st.SessionID || got.Actor != st.Actor {
		t.Fatalf("round-trip failed: got=%+v found=%v err=%v", got, found, err)
	}
}

// TestReadStateLegacyAgentField (Task 18g fix, red-first): a pre-18g state
// file carries the actor under the legacy "agent" key. The new binary must
// resolve it into Actor — with a one-line stderr warning — instead of
// silently degrading commit provenance until the next session start, and
// the next WriteState must rewrite the file under the "actor" key.
func TestReadStateLegacyAgentField(t *testing.T) {
	dir := chdirTemp(t)
	legacy := `{"session_id": "Session/0198ab", "agent": "hermes", "project": "xdmod", "project_id": "Project/xdmod"}`
	if err := os.WriteFile(filepath.Join(dir, StateFile), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	// Capture stderr: the legacy fallback must warn, exactly one line.
	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = oldStderr })

	st, found, err := ReadState()
	w.Close()
	os.Stderr = oldStderr
	warn, _ := io.ReadAll(r)
	if err != nil || !found {
		t.Fatalf("legacy state must decode: found=%v err=%v", found, err)
	}
	if st.Actor != "hermes" {
		t.Fatalf("the legacy \"agent\" field must resolve into Actor, got %q", st.Actor)
	}
	if len(warn) == 0 {
		t.Fatal("the legacy fallback must emit a warning on stderr")
	}
	if n := strings.Count(string(warn), "\n"); n != 1 {
		t.Fatalf("the warning must be one line, got %d lines: %q", n, warn)
	}

	// Self-heal: the next WriteState re-marshals under "actor", so the
	// legacy shape survives exactly one read.
	if err := WriteState(st); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"agent"`) {
		t.Fatalf("the rewritten state must not carry the legacy agent key: %s", b)
	}
	st2, found, err := ReadState()
	if err != nil || !found || st2.Actor != "hermes" {
		t.Fatalf("post-rewrite state lost the actor: %+v found=%v err=%v", st2, found, err)
	}
}
