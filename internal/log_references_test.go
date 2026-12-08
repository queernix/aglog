package internal

import (
	"sort"
	"strings"
	"testing"
)

func TestLogReferencesValidationEdgeAndSeed(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Refs"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())

	loc1 := "arn:aws:ec2:us-east-1:123:instance/i-refs-1"
	loc2 := "arn:aws:ec2:us-east-1:123:instance/i-refs-2"
	id1, id2 := ArtifactID(loc1), ArtifactID(loc2)
	for _, loc := range []string{loc1, loc2} {
		if _, err := captureStdoutErr(t, func() error {
			return CmdArtifactAdd([]string{"--kind", "aws:ec2:instance", "--locator", loc})
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A non-Artifact document for the type check.
	if _, err := c.Post([]map[string]any{{
		"@type": "Concept", "@id": "Concept/not-an-artifact", "label": "not an artifact",
	}}, "tester", "seed concept", false); err != nil {
		t.Fatal(err)
	}

	countActivities := func() int {
		t.Helper()
		acts, err := c.List("Activity")
		if err != nil {
			t.Fatal(err)
		}
		return len(acts)
	}

	// Missing ids fail before any write.
	before := countActivities()
	if err := CmdLog([]string{"--kind", "investigate", "--summary", "bad refs",
		"--references", "Artifact/does-not-exist"}); err == nil ||
		!strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing --references id must fail with not-found: %v", err)
	}
	if after := countActivities(); after != before {
		t.Fatalf("failed reference validation wrote an activity: before=%d after=%d", before, after)
	}
	// Existing non-Artifact ids fail too (schema would reject the edge).
	if err := CmdLog([]string{"--kind", "investigate", "--summary", "bad refs",
		"--references", "Concept/not-an-artifact"}); err == nil ||
		!strings.Contains(err.Error(), "not an Artifact") {
		t.Fatalf("non-Artifact --references id must fail: %v", err)
	}
	if after := countActivities(); after != before {
		t.Fatalf("failed type validation wrote an activity: before=%d after=%d", before, after)
	}

	// Valid references land on Activity.references.
	if err := CmdLog([]string{"--kind", "investigate", "--summary", "refs edge",
		"--references", id1 + "," + id2}); err != nil {
		t.Fatal(err)
	}
	st, found, err := ReadState()
	if err != nil || !found {
		t.Fatalf("state: found=%v err=%v", found, err)
	}
	act, found, err := c.GetOne(st.LastActivityID)
	if err != nil || !found {
		t.Fatalf("activity missing: found=%v err=%v", found, err)
	}
	gotRefs := idList(act, "references")
	sort.Strings(gotRefs)
	wantRefs := []string{id1, id2}
	sort.Strings(wantRefs)
	if len(gotRefs) != 2 || gotRefs[0] != wantRefs[0] || gotRefs[1] != wantRefs[1] {
		t.Fatalf("Activity.references = %v, want %v", gotRefs, wantRefs)
	}

	// Seed identity: same references converge; a different reference set
	// produces a different activity id (no collision).
	if err := CmdLog([]string{"--kind", "verify", "--summary", "seed refs",
		"--references", id1, "--seed"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ = ReadState()
	seed1 := st.LastActivityID
	wantSeed1 := SeedActivityID("verify", "seed refs", nil, nil, []string{id1})
	if seed1 != wantSeed1 {
		t.Fatalf("seeded id = %s, want %s", seed1, wantSeed1)
	}
	if err := CmdLog([]string{"--kind", "verify", "--summary", "seed refs",
		"--references", id1, "--seed"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ = ReadState()
	if st.LastActivityID != seed1 {
		t.Fatalf("same seed + references must converge: %s vs %s", st.LastActivityID, seed1)
	}
	if err := CmdLog([]string{"--kind", "verify", "--summary", "seed refs",
		"--references", id2, "--seed"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ = ReadState()
	if st.LastActivityID == seed1 {
		t.Fatal("distinct reference sets must not collide on one seeded activity")
	}
}

// TestLogLocatorPathAlias pins the migration-007 locator spelling on log:
// --locator marks external objects as produced, and --path is its alias.
func TestLogLocatorPathAlias(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Locator Alias"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	loc1 := "arn:aws:ec2:us-east-1:123:instance/i-log-locator"
	loc2 := "arn:aws:ec2:us-east-1:123:instance/i-log-path"
	if err := CmdLog([]string{"--kind", "implement", "--summary", "via locator",
		"--locator", loc1}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "implement", "--summary", "via path alias",
		"--path", loc2}); err != nil {
		t.Fatal(err)
	}
	for _, loc := range []string{loc1, loc2} {
		doc, found, err := c.GetOne(ArtifactID(loc))
		if err != nil || !found {
			t.Fatalf("log must create the locator artifact %s: found=%v err=%v", loc, found, err)
		}
		if str(doc, "locator") != loc {
			t.Fatalf("artifact locator = %v, want %s", doc["locator"], loc)
		}
	}
}
