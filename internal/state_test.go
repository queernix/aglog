package internal

import (
	"os"
	"path/filepath"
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
	st := State{SessionID: "Session/0198ab", Agent: "hermes", Project: "xdmod", ProjectID: "Project/xdmod"}
	if err := WriteState(st); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(".", StateFile)); err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	got, found, err := ReadState()
	if err != nil || !found || got.SessionID != st.SessionID || got.Agent != st.Agent {
		t.Fatalf("round-trip failed: got=%+v found=%v err=%v", got, found, err)
	}
}
