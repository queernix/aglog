package internal

import (
	"strings"
	"testing"
)

func TestRenderWorkstream(t *testing.T) {
	project := parseProject(map[string]any{"@id": "Project/xdmod", "name": "xdmod", "description": "portal"})
	sessions := []Session{
		parseSession(map[string]any{"@id": "Session/s1", "agent": "Agent/hermes", "project": "Project/xdmod",
			"started_at": "2026-11-29T09:00:00Z", "summary": "shibboleth debugging"}),
	}
	// deliberately out of order — the renderer must sort chronologically
	activities := []Activity{
		parseActivity(map[string]any{"@id": "Activity/a2", "kind": "fix", "summary": "second",
			"at": "2026-11-29T11:00:00Z", "session": "Session/s1"}),
		parseActivity(map[string]any{"@id": "Activity/a1", "kind": "investigate", "summary": "first",
			"at": "2026-11-29T10:00:00Z", "session": "Session/s1"}),
	}
	knowledge := []Knowledge{
		parseKnowledge(map[string]any{"@id": "Knowledge/k1", "statement": "groups claim is a string",
			"at": "2026-11-29T10:30:00Z", "discovered_in": "Activity/a1"}),
	}
	out := RenderWorkstream(project, sessions, activities, knowledge)
	for _, want := range []string{
		"# Workstream: xdmod",
		"1 session(s), 2 activities, 1 lesson(s)",
		"2026-11-29T10:00 — investigate: first",
		"2026-11-29T11:00 — fix: second",
		"groups claim is a string",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	// chronological order
	if strings.Index(out, "first") > strings.Index(out, "second") {
		t.Fatal("activities not chronological")
	}
}
