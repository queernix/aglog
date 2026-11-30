package internal

import (
	"strings"
	"testing"
	"time"
)

func TestBuildReviewFindings(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	projects := []Project{parseProject(map[string]any{"@id": "Project/stale", "name": "stale"})}
	sessions := []Session{
		parseSession(map[string]any{"@id": "Session/old", "project": "Project/stale",
			"started_at": "2026-08-01T10:00:00Z"}),
	}
	activities := []Activity{
		parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix", "summary": "s",
			"at": "2026-11-29T10:00:00Z", "mentions": []any{"Concept/used"}}),
	}
	knowledge := []Knowledge{
		parseKnowledge(map[string]any{"@id": "Knowledge/k1", "statement": "lonely lesson",
			"at": "2026-11-29T10:00:00Z", "about": []any{}}),
	}
	concepts := []Concept{
		parseConcept(map[string]any{"@id": "Concept/orphan", "label": "orphan"}),
		parseConcept(map[string]any{"@id": "Concept/used", "label": "used"}),
	}

	rf := BuildReviewFindings(projects, sessions, activities, knowledge, concepts, now, 30)
	byKind := map[string][]Finding{}
	for _, f := range rf.Findings {
		byKind[f.Kind] = append(byKind[f.Kind], f)
	}
	if len(byKind["orphan_concept"]) != 1 || byKind["orphan_concept"][0].Subject != "Concept/orphan" {
		t.Fatalf("orphans: %+v", rf.Findings)
	}
	if len(byKind["knowledge_without_concepts"]) != 1 || byKind["knowledge_without_concepts"][0].Subject != "Knowledge/k1" {
		t.Fatalf("knowledge: %+v", rf.Findings)
	}
	if len(byKind["stale_project"]) != 1 || byKind["stale_project"][0].Subject != "Project/stale" {
		t.Fatalf("stale: %+v", rf.Findings)
	}
	if rf.ConceptUsage["Concept/used"] != 1 {
		t.Fatalf("usage: %+v", rf.ConceptUsage)
	}
	// "used" must not be an orphan — prefill must point at the real orphan.
	f := byKind["orphan_concept"][0]
	if f.SuggestedObject == nil || *f.SuggestedObject != "Concept/orphan" || *f.SuggestedPredicate != "mentions" {
		t.Fatalf("orphan suggestion: %+v", f)
	}
}

func TestBuildReviewReport(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	projects := []Project{parseProject(map[string]any{"@id": "Project/stale", "name": "stale"})}
	sessions := []Session{
		parseSession(map[string]any{"@id": "Session/old", "project": "Project/stale",
			"started_at": "2026-08-01T10:00:00Z"}),
	}
	activities := []Activity{
		parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix", "summary": "s",
			"at": "2026-11-29T10:00:00Z", "mentions": []any{"Concept/used"}}),
	}
	knowledge := []Knowledge{
		parseKnowledge(map[string]any{"@id": "Knowledge/k1", "statement": "lonely lesson",
			"at": "2026-11-29T10:00:00Z", "about": []any{}}),
	}
	concepts := []Concept{
		parseConcept(map[string]any{"@id": "Concept/orphan", "label": "orphan"}),
		parseConcept(map[string]any{"@id": "Concept/used", "label": "used"}),
	}
	out := BuildReviewReport(projects, sessions, activities, knowledge, concepts, now, 30)
	for _, want := range []string{
		"Concept/orphan",
		"Knowledge/k1",
		"Project/stale", // stale: last session 2026-08-01
		"aglog link Activity/<id> mentions Concept/orphan",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report missing %q:\n%s", want, out)
		}
	}
}
