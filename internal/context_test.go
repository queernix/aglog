package internal

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestScoreText(t *testing.T) {
	if got := ScoreText("Sacct ElapsedRaw is seconds", []string{"sacct", "seconds"}); got != 2 {
		t.Fatalf("score=%d", got)
	}
	if got := ScoreText("nothing here", []string{"sacct"}); got != 0 {
		t.Fatalf("score=%d", got)
	}
}

func TestContextReport(t *testing.T) {
	concepts := []Concept{
		parseConcept(map[string]any{"@id": "Concept/sacct", "label": "sacct"}),
		parseConcept(map[string]any{"@id": "Concept/cert-manager", "label": "cert-manager"}),
	}
	knowledge := []Knowledge{
		parseKnowledge(map[string]any{"@id": "Knowledge/k1", "statement": "sacct ElapsedRaw is seconds",
			"at": "2026-11-30T10:00:00Z", "about": []any{"Concept/sacct"}}),
		parseKnowledge(map[string]any{"@id": "Knowledge/k2", "statement": "unrelated lesson",
			"at": "2026-11-30T11:00:00Z"}),
	}
	activities := []Activity{
		parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix",
			"summary": "fixed sacct regex guard", "at": "2026-11-30T09:00:00Z"}),
	}
	out := ContextReport(knowledge, activities, concepts, []string{"sacct"}, 10)
	if !strings.Contains(out, "sacct ElapsedRaw is seconds") || !strings.Contains(out, "fixed sacct regex guard") {
		t.Fatalf("missing expected hits:\n%s", out)
	}
	if strings.Contains(out, "unrelated lesson") {
		t.Fatalf("non-match leaked into report:\n%s", out)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestContextPositionalThenFlag pins the documented usage
// `aglog context "query terms" --count 3`: Go's flag package stops at the
// first non-flag argument, so the command must rotate the leading query
// positional behind the flags (same fix as CmdKnow). Both argument orders
// must parse; zero or two positionals must still be a usage error.
func TestContextPositionalThenFlag(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--agent", "hermes", "--project", "Context Flag Order"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdKnow([]string{"TerminusDB serves the agent log on 6363", "--about", "terminusdb"}); err != nil {
		t.Fatal(err)
	}

	// query first, flag after — the documented usage
	var out string
	out = captureStdout(t, func() {
		if err := CmdContext([]string{"terminusdb", "--count", "3"}); err != nil {
			t.Errorf("context (positional then flag): %v", err)
		}
	})
	if !strings.Contains(out, "TerminusDB serves the agent log on 6363") {
		t.Errorf("positional-then-flag run missing seeded hit:\n%s", out)
	}

	// flags first must keep working
	out = captureStdout(t, func() {
		if err := CmdContext([]string{"--count", "3", "terminusdb"}); err != nil {
			t.Errorf("context (flag then positional): %v", err)
		}
	})
	if !strings.Contains(out, "TerminusDB serves the agent log on 6363") {
		t.Errorf("flag-then-positional run missing seeded hit:\n%s", out)
	}

	// guards: zero positionals / two positionals stay usage errors
	if err := CmdContext([]string{"--count", "3"}); err == nil || !strings.Contains(err.Error(), "usage: aglog context") {
		t.Errorf("zero positionals: err=%v, want usage error", err)
	}
	if err := CmdContext([]string{"terminusdb", "extra", "--count", "3"}); err == nil || !strings.Contains(err.Error(), "usage: aglog context") {
		t.Errorf("two positionals: err=%v, want usage error", err)
	}
}
