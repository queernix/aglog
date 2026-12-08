package internal

import (
	"sort"
	"strings"
	"testing"
)

// TestKnowReferencesValidationAndEdge mirrors log --references for the
// Knowledge CLI: ids must exist and be Artifacts (before any write), and
// valid ids land on Knowledge.references.
func TestKnowReferencesValidationAndEdge(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Know Refs"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())

	loc1 := "arn:aws:ec2:us-east-1:123:instance/i-know-1"
	loc2 := "arn:aws:iam::123:role/know"
	ids := []string{ArtifactID(loc1), ArtifactID(loc2)}
	for _, loc := range []string{loc1, loc2} {
		if _, err := captureStdoutErr(t, func() error {
			return CmdArtifactAdd([]string{"--kind", "aws:ec2:instance", "--locator", loc})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Post([]map[string]any{{
		"@type": "Concept", "@id": "Concept/not-an-artifact", "label": "not an artifact",
	}}, "tester", "seed concept", false); err != nil {
		t.Fatal(err)
	}

	countKnowledge := func() int {
		t.Helper()
		docs, err := c.List("Knowledge")
		if err != nil {
			t.Fatal(err)
		}
		return len(docs)
	}

	// Missing ids fail before any write.
	before := countKnowledge()
	if err := CmdKnow([]string{"bad refs", "--references", "Artifact/does-not-exist"}); err == nil ||
		!strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing --references id must fail with not-found: %v", err)
	}
	if after := countKnowledge(); after != before {
		t.Fatalf("failed reference validation wrote knowledge: before=%d after=%d", before, after)
	}
	// Existing non-Artifact ids fail too.
	if err := CmdKnow([]string{"bad refs", "--references", "Concept/not-an-artifact"}); err == nil ||
		!strings.Contains(err.Error(), "not an Artifact") {
		t.Fatalf("non-Artifact --references id must fail: %v", err)
	}
	if after := countKnowledge(); after != before {
		t.Fatalf("failed type validation wrote knowledge: before=%d after=%d", before, after)
	}

	if err := CmdKnow([]string{"the instance and role form one boundary",
		"--references", ids[0] + "," + ids[1]}); err != nil {
		t.Fatal(err)
	}
	docs, err := c.List("Knowledge")
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("knowledge docs = %d, want 1", len(docs))
	}
	got := idList(docs[0], "references")
	sort.Strings(got)
	want := append([]string(nil), ids...)
	sort.Strings(want)
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Knowledge.references = %v, want %v", got, want)
	}
}
