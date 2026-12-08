package internal

import "testing"

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"hermes":            "hermes",
		"Cert Manager":      "cert-manager",
		"cert-manager":      "cert-manager",
		"Cert_Manager":      "cert-manager",
		"  OpenShift 4.18 ": "openshift-4-18",
		"sacct/UNLIMITED!":  "sacct-unlimited",
		"---":               "",
		"":                  "",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestArtifactID(t *testing.T) {
	a := ArtifactID("/etc/pki/tls/certs/web.pem")
	b := ArtifactID("/etc/pki/tls/certs/web.pem")
	c := ArtifactID("/etc/pki/tls/certs/other.pem")
	if a != b || !hasPrefix(a, "Artifact/") || a == c {
		t.Fatalf("artifact id not deterministic/distinct: %q %q %q", a, b, c)
	}
}

func TestProjectID(t *testing.T) {
	// The canonical slug is the node identity: casefold + separator
	// collapse make every spelling of one declared name the SAME id.
	a, err := ProjectID("Activity Graph Pilot")
	if err != nil || a != "Project/activity-graph-pilot" {
		t.Fatalf("ProjectID(Activity Graph Pilot) = %q, %v", a, err)
	}
	for _, variant := range []string{"ACTIVITY GRAPH PILOT", "activity  graph—pilot", " Activity Graph Pilot "} {
		b, err := ProjectID(variant)
		if err != nil || b != a {
			t.Fatalf("ProjectID(%q) = %q, %v — want the same node id as %q", variant, b, err, a)
		}
	}
	// A name with no letters or digits normalizes to an empty slug: a
	// project node can never be keyed at "Project/" — refuse.
	if _, err := ProjectID("!!!"); err == nil {
		t.Fatal("ProjectID must refuse a name that normalizes to an empty slug")
	}
}

func TestSeedActivityID(t *testing.T) {
	produced := []string{"Artifact/aaa", "Artifact/bbb"}
	mentions := []string{"Concept/terminusdb", "Concept/go"}
	references := []string{"Artifact/instance", "Artifact/role"}
	a := SeedActivityID("implement", "built the aglog CLI", produced, mentions, references)
	b := SeedActivityID("implement", "built the aglog CLI",
		[]string{"Artifact/bbb", "Artifact/aaa"}, []string{"Concept/go", "Concept/terminusdb"},
		[]string{"Artifact/role", "Artifact/instance"})
	if a != b {
		t.Fatalf("set order must not change the seed identity: %q vs %q", a, b)
	}
	if !hasPrefix(a, "Activity/") || len(a) != len("Activity/")+16 {
		t.Fatalf("seed activity id must be Activity/<16 hex>: %q", a)
	}
	// Every identity component matters.
	distinct := []string{
		SeedActivityID("verify", "built the aglog CLI", produced, mentions, references),
		SeedActivityID("implement", "built something else", produced, mentions, references),
		SeedActivityID("implement", "built the aglog CLI", []string{"Artifact/ccc"}, mentions, references),
		SeedActivityID("implement", "built the aglog CLI", produced, []string{"Concept/go"}, references),
		SeedActivityID("implement", "built the aglog CLI", produced, mentions, []string{"Artifact/instance"}),
	}
	for _, d := range distinct {
		if d == a {
			t.Fatalf("seed identity must distinguish every component: %q", d)
		}
	}
	// Same inputs across runs (determinism) — the same seed event twice is
	// the SAME node (the idempotency contract).
	if SeedActivityID("implement", "built the aglog CLI", produced, mentions, references) != a {
		t.Fatal("SeedActivityID must be deterministic")
	}
}

func TestSeedKnowledgeID(t *testing.T) {
	a := SeedKnowledgeID("aglog test lesson", []string{"Concept/terminusdb", "Concept/go"})
	b := SeedKnowledgeID("aglog test lesson", []string{"Concept/go", "Concept/terminusdb"})
	if a != b || !hasPrefix(a, "Knowledge/") {
		t.Fatalf("seed knowledge id must be deterministic and order-insensitive: %q vs %q", a, b)
	}
	if c := SeedKnowledgeID("a different lesson", []string{"Concept/terminusdb"}); c == a {
		t.Fatalf("seed knowledge identity must distinguish statements: %q", c)
	}
	if c := SeedKnowledgeID("aglog test lesson", []string{"Concept/go"}); c == a {
		t.Fatalf("seed knowledge identity must distinguish about sets: %q", c)
	}
}

func TestNameEntryID(t *testing.T) {
	a := NameEntryID("Project/target", "Old Name", "2026-11-01T00:00:00Z", "2026-12-07T00:00:00Z")
	b := NameEntryID("Project/target", "Old Name", "2026-11-01T00:00:00Z", "2026-12-08T00:00:00Z")
	if !hasPrefix(a, "NameEntry/") || a == b {
		t.Fatalf("name-entry id must be NameEntry/<hash> and interval-sensitive: %q %q", a, b)
	}
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }

// TestSeedActivityIDPre007Compatibility pins the migration-007 seed-id
// rule: the reference component is appended only when non-empty, so an
// activity without references keeps the exact pre-007 id (an empty
// trailing component would silently re-key every seeded activity).
func TestSeedActivityIDPre007Compatibility(t *testing.T) {
	produced := []string{"Artifact/aaa", "Artifact/bbb"}
	mentions := []string{"Concept/go", "Concept/terminusdb"}
	oldAlgorithm := hashID("Activity", "implement", "built the aglog CLI",
		joinSorted(produced), joinSorted(mentions))

	if got := SeedActivityID("implement", "built the aglog CLI", produced, mentions, nil); got != oldAlgorithm {
		t.Fatalf("no-reference seed = %q, want the pre-007 id %q", got, oldAlgorithm)
	}
	if got := SeedActivityID("implement", "built the aglog CLI", produced, mentions, []string{}); got != oldAlgorithm {
		t.Fatalf("empty-reference seed = %q, want the pre-007 id %q", got, oldAlgorithm)
	}

	// Non-empty references still change the id, deterministically and
	// order-insensitively.
	refs := []string{"Artifact/instance", "Artifact/role"}
	a := SeedActivityID("implement", "built the aglog CLI", produced, mentions, refs)
	b := SeedActivityID("implement", "built the aglog CLI",
		[]string{"Artifact/bbb", "Artifact/aaa"}, []string{"Concept/terminusdb", "Concept/go"},
		[]string{"Artifact/role", "Artifact/instance"})
	if a != b {
		t.Fatalf("reference set order must not change the seed identity: %q vs %q", a, b)
	}
	if a == oldAlgorithm {
		t.Fatal("a non-empty reference set must change the seed id")
	}
}
