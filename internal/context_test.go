package internal

import (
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
