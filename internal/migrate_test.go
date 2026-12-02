package internal

// Task 18g — Actor model + schema-migration framework. Red-first tests for
// the migration registry, migrations 001/002 (native /api/migration), the
// MigrationRecord convergence ground truth, the version-skew init guard,
// the Actor schema/model wire, and the actor CLI semantics live here.

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// --- legacy schema fixture -------------------------------------------------
//
// legacySchemaDocs is the PRE-18g canonical schema (the a264c76 SchemaDocs):
// the Agent class, Session.agent, no actor_type/actors/MigrationRecord.
// Migrations are tested against databases built on it — exactly the state
// the live admin/agentlog DB is in before its migration.

func legacySchemaDocs() []map[string]any {
	opt := func(class string) map[string]any { return map[string]any{"@type": "Optional", "@class": class} }
	set := func(class string) map[string]any { return map[string]any{"@type": "Set", "@class": class} }
	key := map[string]any{"@type": "UuidV7"}
	embedding := func(query, template string) map[string]any {
		return map[string]any{"embedding": map[string]any{"query": query, "template": template}}
	}
	return []map[string]any{
		{"@type": "@context",
			"@base":     "terminusdb:///data/",
			"@schema":   "terminusdb:///schema#",
			"@metadata": map[string]any{"terminusdb": map[string]any{"options": []string{"store_indices"}}}},
		{"@type": "Class", "@id": "Agent", "@key": key,
			"name":        "xsd:string",
			"description": opt("xsd:string")},
		{"@type": "Class", "@id": "Project", "@key": key,
			"name":         "xsd:string",
			"description":  opt("xsd:string"),
			"status":       opt("xsd:string"),
			"started_at":   opt("xsd:dateTime"),
			"repositories": set("Repository")},
		{"@type": "Class", "@id": "Session", "@key": key,
			"agent":      "Agent",
			"project":    opt("Project"),
			"repository": opt("Repository"),
			"started_at": opt("xsd:dateTime"),
			"ended_at":   opt("xsd:dateTime"),
			"summary":    opt("xsd:string"),
			"cwd":        opt("xsd:string"),
			"model":      opt("xsd:string"),
			"provider":   opt("xsd:string"),
			"parent":     opt("Session")},
		{"@type": "Class", "@id": "Activity", "@key": key,
			"kind":       "xsd:string",
			"summary":    "xsd:string",
			"detail":     opt("xsd:string"),
			"at":         "xsd:dateTime",
			"session":    "Session",
			"part_of":    opt("Activity"),
			"mentions":   set("Concept"),
			"produced":   set("Artifact"),
			"related_to": set("Activity"),
			"outcome":    opt("xsd:string"),
			"@metadata": embedding(
				"query($id: ID){ Activity(id: $id) { summary detail } }",
				"{{summary}}. {{detail}}")},
		{"@type": "Class", "@id": "Concept", "@key": key,
			"label":       "xsd:string",
			"description": opt("xsd:string")},
		{"@type": "Class", "@id": "Knowledge", "@key": key,
			"statement":     "xsd:string",
			"detail":        opt("xsd:string"),
			"at":            "xsd:dateTime",
			"discovered_in": opt("Activity"),
			"about":         set("Concept"),
			"supersedes":    opt("Knowledge"),
			"@metadata": embedding(
				"query($id: ID){ Knowledge(id: $id) { statement detail } }",
				"{{statement}}. {{detail}}")},
		{"@type": "Class", "@id": "Artifact", "@key": key,
			"path":       "xsd:string",
			"kind":       opt("xsd:string"),
			"at":         "xsd:dateTime",
			"repository": opt("Repository"),
			"commit":     opt("xsd:string")},
		{"@type": "Class", "@id": "Repository",
			"@key":   map[string]any{"@type": "Lexical", "@fields": []string{"name"}},
			"name":   "xsd:string",
			"remote": opt("xsd:string"),
			"path":   opt("xsd:string")},
		{"@type": "Class", "@id": "AglogQuery",
			"@key":    map[string]any{"@type": "Lexical", "@fields": []string{"name"}},
			"name":    "xsd:string",
			"version": "xsd:integer",
			"ast":     "xsd:string"},
	}
}

// legacyTestDB builds a throwaway DB on the pre-18g schema with a controlled
// corpus: 2 Agents, 2 Sessions (one per agent), 3 Activities (2 on s1, 1 on
// s2), 1 Concept mentioned by one activity. This is the migration fixture —
// the exact state migrations 001/002 must transform.
func legacyTestDB(t *testing.T) *Client {
	t.Helper()
	c := testClient(t)
	if err := c.CreateDB("aglog legacy test", "pre-18g schema"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Post([]map[string]any{
		{"@type": "Agent", "@id": "Agent/hermes", "name": "hermes"},
		{"@type": "Agent", "@id": "Agent/claude", "name": "claude"},
		{"@type": "Project", "@id": "Project/legacy", "name": "legacy"},
		{"@type": "Concept", "@id": "Concept/sacct", "label": "sacct"},
		{"@type": "Session", "@id": "Session/s1", "agent": "Agent/hermes",
			"project": "Project/legacy", "started_at": "2026-11-29T09:00:00Z"},
		{"@type": "Session", "@id": "Session/s2", "agent": "Agent/claude",
			"project": "Project/legacy", "started_at": "2026-11-29T12:00:00Z"},
		{"@type": "Activity", "@id": "Activity/a1", "kind": "fix", "summary": "fixed parser",
			"at": "2026-11-29T10:00:00Z", "session": "Session/s1",
			"mentions": []any{"Concept/sacct"}, "produced": []any{}},
		{"@type": "Activity", "@id": "Activity/a2", "kind": "implement", "summary": "built export",
			"at": "2026-11-29T11:00:00Z", "session": "Session/s1",
			"mentions": []any{}, "produced": []any{}, "outcome": "ok"},
		{"@type": "Activity", "@id": "Activity/a3", "kind": "verify", "summary": "acceptance smoke",
			"at": "2026-11-29T12:30:00Z", "session": "Session/s2",
			"mentions": []any{}, "produced": []any{}},
	}, "tester", "legacy corpus", false); err != nil {
		t.Fatal(err)
	}
	return c
}

// --- registry (pure) --------------------------------------------------------

func TestMigrationsOrdered(t *testing.T) {
	if len(migrations) < 2 {
		t.Fatalf("registry must carry migrations 001 and 002, got %d", len(migrations))
	}
	for i, m := range migrations {
		if m.ID == "" || m.Description == "" || m.DryRun == nil || m.Apply == nil {
			t.Fatalf("migration %d incomplete: %+v", i, m)
		}
		if i > 0 && migrations[i-1].ID >= m.ID {
			t.Fatalf("registry out of order: %s before %s", migrations[i-1].ID, m.ID)
		}
	}
	if migrations[0].ID != "001" || migrations[1].ID != "002" {
		t.Fatalf("want [001 002], got [%s %s]", migrations[0].ID, migrations[1].ID)
	}
	if _, ok := migrationByID("001"); !ok {
		t.Fatal("migrationByID(001) not found")
	}
	if _, ok := migrationByID("999"); ok {
		t.Fatal("migrationByID(999) must not resolve")
	}
}

// --- canonical schema (pure) ------------------------------------------------

func TestSchemaActorModelDocs(t *testing.T) {
	docs := SchemaDocs()
	classes := 0
	for _, d := range docs {
		if typeOf(d) == "Class" {
			classes++
		}
	}
	if classes != 10 {
		t.Fatalf("schema must carry 10 classes (Actor renamed + MigrationRecord added), got %d", classes)
	}

	actor := findClass(t, docs, "Actor")
	if actor["name"] != "xsd:string" {
		t.Fatalf("Actor.name must be xsd:string, got %v", actor["name"])
	}
	// actor_type: a PLAIN REQUIRED xsd:string — exactly the property shape
	// the native migration produces (verified live on rc3: the post-migration
	// schema listing shows "actor_type": "xsd:string"; the default lives in
	// engine metadata, not the class doc). init ≡ migrate-to-head requires
	// SchemaDocs to emit the identical doc.
	if got := actor["actor_type"]; got != "xsd:string" {
		t.Fatalf("Actor.actor_type must be plain xsd:string, got %v", got)
	}
	for _, d := range docs {
		if typeOf(d) == "Class" && idOf(d) == "Agent" {
			t.Fatal("the Agent class must be gone from the canonical schema (renamed to Actor)")
		}
	}

	sess := findClass(t, docs, "Session")
	if got := sess["actor"]; got != "Actor" {
		t.Fatalf("Session.actor must be a required Actor edge, got %v", got)
	}
	if _, ok := sess["agent"]; ok {
		t.Fatal("Session.agent must be gone from the canonical schema")
	}

	act := findClass(t, docs, "Activity")
	actors, ok := act["actors"].(map[string]any)
	if !ok || actors["@type"] != "Set" || actors["@class"] != "Actor" {
		t.Fatalf("Activity.actors must be Set<Actor>, got %v", act["actors"])
	}

	mr := findClass(t, docs, "MigrationRecord")
	key, ok := mr["@key"].(map[string]any)
	if !ok || key["@type"] != "Lexical" {
		t.Fatalf("MigrationRecord must be Lexical-keyed, got %v", mr["@key"])
	}
	if fields, ok := key["@fields"].([]string); !ok || len(fields) != 1 || fields[0] != "id" {
		t.Fatalf("MigrationRecord key must be Lexical over [id] (ids: MigrationRecord/001), got %v", key["@fields"])
	}
	if mr["id"] != "xsd:string" || mr["description"] != "xsd:string" || mr["applied_at"] != "xsd:dateTime" {
		t.Fatalf("MigrationRecord fields: %v", mr)
	}
}

// --- typed model wire (pure) ------------------------------------------------

func TestModelActorRoundTrip(t *testing.T) {
	a := parseActor(map[string]any{"@type": "Actor", "@id": "Actor/jamie",
		"name": "jamie", "actor_type": "human", "description": "the human"})
	if a.ID() != "Actor/jamie" || a.Type() != "Actor" || a.Name() != "jamie" ||
		a.ActorType() != "human" || a.Description() != "the human" {
		t.Fatalf("parseActor: %+v", a)
	}
	back, ok := a.Raw()["actor_type"]
	if !ok || back != "human" {
		t.Fatalf("Raw() must emit actor_type explicitly (the CLI always writes provenance): %v", a.Raw())
	}

	// Session wire: the actor edge (required) under the "actor" key.
	s := parseSession(map[string]any{"@id": "Session/s1", "actor": "Actor/hermes"})
	if s.ActorID() != "Actor/hermes" {
		t.Fatalf("parseSession actor: %+v", s)
	}
	if str(s.Raw(), "actor") != "Actor/hermes" {
		t.Fatalf("Session.Raw() must emit actor: %v", s.Raw())
	}
	if _, ok := s.Raw()["agent"]; ok {
		t.Fatal("Session.Raw() must not emit the removed agent key")
	}

	// Activity wire: the actors set parses; Raw omits an EMPTY set (the
	// empty actors set is never written).
	act := parseActivity(map[string]any{"@id": "Activity/a1",
		"actors": []any{"Actor/hermes", "Actor/jamie"}})
	if len(act.Actors()) != 2 || act.Actors()[0] != "Actor/hermes" || act.Actors()[1] != "Actor/jamie" {
		t.Fatalf("parseActivity actors: %+v", act)
	}
	if got, ok := act.Raw()["actors"].([]string); !ok || len(got) != 2 || got[0] != "Actor/hermes" {
		t.Fatalf("Activity.Raw() must emit actors: %v", act.Raw())
	}
	empty := parseActivity(map[string]any{"@id": "Activity/a2"})
	if len(empty.Actors()) != 0 {
		t.Fatalf("missing actors parses empty: %+v", empty)
	}
	if _, ok := empty.Raw()["actors"]; ok {
		t.Fatal("Activity.Raw() must omit an empty actors set (never written)")
	}
}

// --- graph deviation rule (pure) ---------------------------------------------

func TestGraphDeviationRule(t *testing.T) {
	actors := []Actor{
		parseActor(map[string]any{"@id": "Actor/hermes", "name": "hermes", "actor_type": "agent"}),
		parseActor(map[string]any{"@id": "Actor/jamie", "name": "jamie", "actor_type": "human"}),
	}
	sessions := []Session{parseSession(map[string]any{"@id": "Session/s1", "actor": "Actor/hermes"})}
	activities := []Activity{
		// primary only: NO actors edge may render (this is the backfilled
		// shape every ordinary activity has after 002).
		parseActivity(map[string]any{"@id": "Activity/primary-only", "session": "Session/s1",
			"actors": []any{"Actor/hermes"}}),
		// pure deviation: one actors edge.
		parseActivity(map[string]any{"@id": "Activity/deviant", "session": "Session/s1",
			"actors": []any{"Actor/jamie"}}),
		// primary + deviator: only the deviating edge renders.
		parseActivity(map[string]any{"@id": "Activity/pair", "session": "Session/s1",
			"actors": []any{"Actor/hermes", "Actor/jamie"}}),
	}
	g := BuildGraph(actors, nil, sessions, activities, nil, nil, nil, nil)
	var actorsLinks []Link
	sessionActorLinks := 0
	for _, l := range g.Links {
		switch l.Rel {
		case "actors":
			actorsLinks = append(actorsLinks, l)
		case "actor":
			sessionActorLinks++
		case "agent":
			t.Fatalf("the session→actor link rel must be \"actor\", got a legacy \"agent\" link: %+v", l)
		}
	}
	if len(actorsLinks) != 2 {
		t.Fatalf("exactly 2 deviation actors edges (deviant + pair's jamie), got %d: %+v", len(actorsLinks), actorsLinks)
	}
	for _, l := range actorsLinks {
		if l.Target != "Actor/jamie" {
			t.Fatalf("only deviating actors edges render, got %s", l.Target)
		}
	}
	if sessionActorLinks != 1 {
		t.Fatalf("session→actor rel renamed: %d links", sessionActorLinks)
	}
	// node kind: Actor, never Agent
	for _, n := range g.Nodes {
		if n.Type == "Agent" {
			t.Fatalf("node kind must be Actor, found Agent node: %+v", n)
		}
	}
}

// --- migration 001 (live) ----------------------------------------------------

func TestMigration001DryRunCountsAndSchema(t *testing.T) {
	c := legacyTestDB(t)
	m, _ := migrationByID("001")
	dry, err := m.DryRun(c)
	if err != nil {
		t.Fatal(err)
	}
	// instance_operations = 2×agents + sessions (MoveClass rewrites each
	// Agent doc and its type triple; MoveClassProperty rewires each session
	// edge). Controlled corpus: 2 agents, 2 sessions → 6 (cross-checked
	// against the live DB: 1 agent, 19 sessions → 21).
	if dry.InstanceOperations != 6 {
		t.Fatalf("instance_operations = %d, want 6 (2 agents × 2 + 2 sessions)", dry.InstanceOperations)
	}
	if dry.SchemaOperations != 3 {
		t.Fatalf("schema_operations = %d, want 3 (MoveClass, CreateClassProperty, MoveClassProperty)", dry.SchemaOperations)
	}
	// the verbose post-migration schema is the gate input: Agent gone,
	// Actor present with actor_type, Session.actor.
	var actor, session map[string]any
	sawAgent := false
	for _, d := range dry.PostSchema {
		switch idOf(d) {
		case "Agent":
			sawAgent = true
		case "Actor":
			actor = d
		case "Session":
			session = d
		}
	}
	if sawAgent {
		t.Fatal("post-migration schema must not contain the Agent class")
	}
	if actor == nil || actor["actor_type"] != "xsd:string" {
		t.Fatalf("post-migration Actor doc: %v", actor)
	}
	if session == nil || session["actor"] != "Actor" {
		t.Fatalf("post-migration Session doc: %v", session)
	}
}

func TestMigrationDryRunWritesNothing(t *testing.T) {
	c := legacyTestDB(t)
	for _, m := range migrations {
		if _, err := m.DryRun(c); err != nil {
			t.Fatalf("dry-run %s: %v", m.ID, err)
		}
	}
	schema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	sawAgent, sawActor := false, false
	for _, d := range schema {
		if typeOf(d) == "Class" {
			if idOf(d) == "Agent" {
				sawAgent = true
			}
			if idOf(d) == "Actor" {
				sawActor = true
			}
		}
	}
	if !sawAgent || sawActor {
		t.Fatalf("dry-run must leave the schema untouched (Agent=%v Actor=%v)", sawAgent, sawActor)
	}
	recs, err := AppliedMigrations(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("dry-run must write no MigrationRecords: %v", recs)
	}
}

func TestMigration001Apply(t *testing.T) {
	c := legacyTestDB(t)
	m, _ := migrationByID("001")
	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}

	// Agent class gone from the live schema; Actor present.
	schema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	findClass(t, schema, "Actor")
	for _, d := range schema {
		if typeOf(d) == "Class" && idOf(d) == "Agent" {
			t.Fatal("Agent class still present after 001")
		}
	}

	// Docs moved in place: Agent/hermes → Actor/hermes (same relative id,
	// actor_type backfilled "agent"); no Agent docs remain.
	actors, err := c.Actors()
	if err != nil {
		t.Fatal(err)
	}
	if len(actors) != 2 {
		t.Fatalf("node count not preserved: 2 Agents must become 2 Actors, got %d", len(actors))
	}
	hermes, found, err := c.GetOne("Actor/hermes")
	if err != nil || !found {
		t.Fatalf("Actor/hermes missing: %v %v", found, err)
	}
	if str(hermes, "actor_type") != "agent" {
		t.Fatalf("moved Actor doc must carry actor_type \"agent\" (everything pre-actor was an AI actor): %v", hermes)
	}
	if _, found, _ := c.GetOne("Agent/hermes"); found {
		t.Fatal("Agent/hermes must be gone (moved, not copied)")
	}

	// Session edges rewired 1:1.
	sessions, err := c.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("session count changed: %d", len(sessions))
	}
	for _, s := range sessions {
		if s.ActorID() == "" {
			t.Fatalf("session %s lost its actor edge", s.ID())
		}
	}

	// The first migration bootstraps the MigrationRecord class and writes
	// its own record — the convergence ground truth.
	recs, err := AppliedMigrations(c)
	if err != nil {
		t.Fatal(err)
	}
	if !recs["001"] {
		t.Fatalf("MigrationRecord/001 not written: %v", recs)
	}
	rec, found, err := c.GetOne("MigrationRecord/001")
	if err != nil || !found {
		t.Fatalf("record doc missing: %v %v", found, err)
	}
	if str(rec, "description") != m.Description || str(rec, "applied_at") == "" {
		t.Fatalf("bad record doc: %v", rec)
	}

	// Apply is step-idempotent: re-running skips every completed step and
	// changes nothing (the multi-commit resume rule).
	if err := m.Apply(c); err != nil {
		t.Fatalf("re-apply after full success must be a state-checked no-op, got: %v", err)
	}
	actors2, _ := c.Actors()
	if len(actors2) != 2 {
		t.Fatalf("no-op re-apply changed the data: %d actors", len(actors2))
	}
}

// --- migration 002 (live) ----------------------------------------------------

func TestMigration002Apply(t *testing.T) {
	c := legacyTestDB(t)
	mig1, _ := migrationByID("001")
	if err := mig1.Apply(c); err != nil {
		t.Fatal(err)
	}
	m, _ := migrationByID("002")

	// Dry-run: a pure schema op — zero instance operations, one schema op.
	dry, err := m.DryRun(c)
	if err != nil {
		t.Fatal(err)
	}
	if dry.InstanceOperations != 0 {
		t.Fatalf("002 is pure weakening: instance_operations = %d, want 0", dry.InstanceOperations)
	}
	if dry.SchemaOperations != 1 {
		t.Fatalf("schema_operations = %d, want 1", dry.SchemaOperations)
	}

	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}

	// Backfill: every activity gets actors = [its session's actor] — the
	// join ran, the count equals the activity count, each set is exactly
	// the primary (no deviation in this corpus).
	activities, err := c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	if len(activities) != 3 {
		t.Fatalf("activity count changed: %d", len(activities))
	}
	for _, a := range activities {
		primary := "Actor/hermes"
		if a.SessionID() == "Session/s2" {
			primary = "Actor/claude"
		}
		got := a.Actors()
		if len(got) != 1 || got[0] != primary {
			t.Fatalf("activity %s actors = %v, want [%s]", a.ID(), got, primary)
		}
	}

	// Schema: Activity.actors landed natively; records converge.
	schema, _ := c.ListSchema()
	act := findClass(t, schema, "Activity")
	if actors, ok := act["actors"].(map[string]any); !ok || actors["@type"] != "Set" || actors["@class"] != "Actor" {
		t.Fatalf("Activity.actors missing from live schema: %v", act["actors"])
	}
	recs, _ := AppliedMigrations(c)
	if !recs["001"] || !recs["002"] {
		t.Fatalf("records after 002: %v", recs)
	}

	// Idempotent re-apply (resume rule: schema step skipped, backfill adds
	// nothing, record untouched).
	if err := m.Apply(c); err != nil {
		t.Fatalf("re-apply must be a no-op: %v", err)
	}
	activities2, _ := c.Activities()
	for _, a := range activities2 {
		if len(a.Actors()) != 1 {
			t.Fatalf("no-op re-apply duplicated actors edges on %s: %v", a.ID(), a.Actors())
		}
	}
}

// --- init ≡ migrate-to-head invariant (live) -----------------------------------

func TestInitEqualsMigrateToHead(t *testing.T) {
	// DB A: fresh init.
	dbA := fmt.Sprintf("aglog_invariant_a_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", dbA)
	cA := NewClient(LoadConfig())
	_ = cA.DeleteDB()
	t.Cleanup(func() { _ = cA.DeleteDB() })
	if err := CmdInit(nil); err != nil {
		t.Fatal(err)
	}

	// DB B: legacy schema + corpus, migrated to head.
	dbB := fmt.Sprintf("aglog_invariant_b_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", dbB)
	cB := NewClient(LoadConfig())
	_ = cB.DeleteDB()
	t.Cleanup(func() { _ = cB.DeleteDB() })
	if err := cB.CreateDB("legacy", "invariant source"); err != nil {
		t.Fatal(err)
	}
	if err := cB.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}
	if _, err := cB.Post([]map[string]any{
		{"@type": "Agent", "@id": "Agent/hermes", "name": "hermes"},
		{"@type": "Project", "@id": "Project/legacy", "name": "legacy"},
		{"@type": "Session", "@id": "Session/s1", "agent": "Agent/hermes",
			"project": "Project/legacy", "started_at": "2026-11-29T09:00:00Z"},
		{"@type": "Activity", "@id": "Activity/a1", "kind": "fix", "summary": "fixed parser",
			"at": "2026-11-29T10:00:00Z", "session": "Session/s1",
			"mentions": []any{}, "produced": []any{}},
	}, "tester", "legacy corpus", false); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if err := m.Apply(cB); err != nil {
			t.Fatalf("migrate %s: %v", m.ID, err)
		}
	}

	// Identical schema (canonical JSON per doc, keyed by @id).
	schemaA, err := cA.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	schemaB, err := cB.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	if !schemaDocsEqual(schemaA, schemaB) {
		t.Fatalf("schema drift between fresh init and migrate-to-head:\ninit:    %s\nmigrated: %s",
			canonicalDocs(schemaA), canonicalDocs(schemaB))
	}

	// Identical MigrationRecords (both paths write the registry records).
	recsA, err := AppliedMigrations(cA)
	if err != nil {
		t.Fatal(err)
	}
	recsB, err := AppliedMigrations(cB)
	if err != nil {
		t.Fatal(err)
	}
	if len(recsA) != len(migrations) || len(recsB) != len(migrations) {
		t.Fatalf("records must converge on the full registry: init=%v migrated=%v", recsA, recsB)
	}
	for _, m := range migrations {
		if !recsA[m.ID] || !recsB[m.ID] {
			t.Fatalf("migration %s missing from records: init=%v migrated=%v", m.ID, recsA, recsB)
		}
	}

	// init on the migrated DB stays idempotent (re-run must succeed).
	if err := CmdInit(nil); err != nil {
		t.Fatalf("re-init on a migrated DB must succeed: %v", err)
	}
}

// --- version-skew guard (live) -------------------------------------------------

func TestInitRefusesLegacySchema(t *testing.T) {
	db := fmt.Sprintf("aglog_skew_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", db)
	c := NewClient(LoadConfig())
	_ = c.DeleteDB()
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := c.CreateDB("legacy", "skew guard"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}
	err := CmdInit(nil)
	if err == nil {
		t.Fatal("init against a pre-actor schema must refuse")
	}
	if !strings.Contains(err.Error(), "aglog migrate") {
		t.Fatalf("the refusal must point at aglog migrate, got: %v", err)
	}
	// nothing was written onto the legacy DB: the Agent class is intact and
	// no MigrationRecord/Actor classes landed.
	schema, _ := c.ListSchema()
	for _, d := range schema {
		if idOf(d) == "Actor" || idOf(d) == "MigrationRecord" {
			t.Fatalf("refused init must not have written schema docs: found %s", idOf(d))
		}
	}
}

// --- CLI surface (live) ----------------------------------------------------------

func TestCmdMigrateListAndDispatch(t *testing.T) {
	// No-args usage error and unknown id are DB-independent.
	if err := CmdMigrate(nil); err == nil {
		t.Fatal("aglog migrate with no args must be a usage error")
	}
	if err := CmdMigrate([]string{"999"}); err == nil ||
		!strings.Contains(err.Error(), "unknown migration") {
		t.Fatalf("unknown migration id must error, got: %v", err)
	}

	db := fmt.Sprintf("aglog_migrate_cli_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", db)
	c := NewClient(LoadConfig())
	_ = c.DeleteDB()
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := c.CreateDB("cli", "migrate list"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}

	// Both registry entries pending on a legacy DB.
	recs, err := AppliedMigrations(c)
	if err != nil || len(recs) != 0 {
		t.Fatalf("legacy DB must have no records: %v %v", recs, err)
	}

	// Apply 001 via the CLI; re-apply is a no-op ERROR.
	if err := CmdMigrate([]string{"001"}); err != nil {
		t.Fatal(err)
	}
	err = CmdMigrate([]string{"001"})
	if err == nil || !strings.Contains(err.Error(), "already applied") {
		t.Fatalf("re-apply after full success must be a no-op error, got: %v", err)
	}
	if err := CmdMigrate([]string{"002"}); err != nil {
		t.Fatal(err)
	}
	recs, err = AppliedMigrations(c)
	if err != nil || len(recs) != 2 {
		t.Fatalf("both migrations applied: %v %v", recs, err)
	}
}

// TestCmdMigrateEnforcesRegistryOrder (Task 18g fix, red-first): `aglog
// migrate <id>` must REFUSE with intent when any EARLIER registry entry is
// not yet applied — applying 002 on an unmigrated DB used to surface the
// engine's raw api:SchemaCheckFailure ('not_a_class_or_base_type Actor')
// instead. The refusal names the first pending predecessor and writes
// nothing; in-order application still succeeds end to end.
func TestCmdMigrateEnforcesRegistryOrder(t *testing.T) {
	db := fmt.Sprintf("aglog_migrate_order_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", db)
	c := NewClient(LoadConfig())
	_ = c.DeleteDB()
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := c.CreateDB("cli", "migrate order"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}

	err := CmdMigrate([]string{"002"})
	if err == nil {
		t.Fatal("applying 002 on an unmigrated DB must refuse")
	}
	if !strings.Contains(err.Error(), "apply migration 001 first") {
		t.Fatalf("the refusal must name the first pending predecessor, got: %v", err)
	}
	if strings.Contains(err.Error(), "SchemaCheckFailure") ||
		strings.Contains(err.Error(), "not_a_class_or_base_type") {
		t.Fatalf("the refusal must be intent, not a raw engine error: %v", err)
	}

	// The refusal wrote nothing: no records, schema untouched.
	recs, err := AppliedMigrations(c)
	if err != nil || len(recs) != 0 {
		t.Fatalf("refusal must write no MigrationRecords: %v %v", recs, err)
	}
	schema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	act := findClass(t, schema, "Activity")
	if _, ok := act["actors"]; ok {
		t.Fatalf("refusal must not touch the schema: %v", act["actors"])
	}

	// In-order application still succeeds end to end.
	if err := CmdMigrate([]string{"001"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdMigrate([]string{"002"}); err != nil {
		t.Fatal(err)
	}
	recs, err = AppliedMigrations(c)
	if err != nil || len(recs) != 2 {
		t.Fatalf("in-order apply must land both records: %v %v", recs, err)
	}
}

// --- actor resolution at log time (live) ------------------------------------------

func TestResolveActivityActors(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("actors", "resolution"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Post([]map[string]any{
		{"@type": "Actor", "@id": "Actor/hermes", "name": "hermes", "actor_type": "agent"},
		{"@type": "Project", "@id": "Project/actors", "name": "actors"},
		{"@type": "Session", "@id": "Session/s1", "actor": "Actor/hermes",
			"project": "Project/actors", "started_at": "2026-11-29T09:00:00Z"},
	}, "tester", "actor corpus", false); err != nil {
		t.Fatal(err)
	}

	// No specs: resolves to [session.actor] at write time.
	ids, err := resolveActivityActors(c, nil, "Session/s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "Actor/hermes" {
		t.Fatalf("default resolution = [session.actor], got %v", ids)
	}

	// Bare name resolves only a pre-existing actor.
	ids, err = resolveActivityActors(c, []string{"hermes"}, "Session/s1", nil)
	if err != nil || len(ids) != 1 || ids[0] != "Actor/hermes" {
		t.Fatalf("bare existing actor: %v %v", ids, err)
	}

	// Bare UNKNOWN name is a usage error — a new actor requires the type.
	_, err = resolveActivityActors(c, []string{"jamie"}, "Session/s1", nil)
	if err == nil || !strings.Contains(err.Error(), "jamie") || !strings.Contains(err.Error(), ":") {
		t.Fatalf("bare unknown actor must be a usage error naming the type segment, got: %v", err)
	}

	// name:type creates a new actor with explicit provenance.
	ids, err = resolveActivityActors(c, []string{"jamie:human"}, "Session/s1", nil)
	if err != nil || len(ids) != 1 || ids[0] != "Actor/jamie" {
		t.Fatalf("name:type creation: %v %v", ids, err)
	}
	jamie, found, _ := c.GetOne("Actor/jamie")
	if !found || str(jamie, "actor_type") != "human" {
		t.Fatalf("new actor must carry the explicit type: %v", jamie)
	}

	// Repeatable: a pair-work set resolves in order.
	ids, err = resolveActivityActors(c, []string{"hermes", "jamie:human"}, "Session/s1", nil)
	if err != nil || len(ids) != 2 || ids[0] != "Actor/hermes" || ids[1] != "Actor/jamie" {
		t.Fatalf("repeatable specs: %v %v", ids, err)
	}

	// Invalid type values are refused before any write.
	for _, bad := range []string{"x:robot", "jamie:"} {
		if _, err := resolveActivityActors(c, []string{bad}, "Session/s1", nil); err == nil ||
			!strings.Contains(err.Error(), "actor_type") {
			t.Fatalf("invalid actor spec %q must fail before any write: %v", bad, err)
		}
	}
	if _, found, _ := c.GetOne("Actor/x"); found {
		t.Fatal("invalid spec must not have created an actor")
	}
}

// --- actor_type is queryable at the DB level (live) ---------------------------

func TestActorTypeQuery(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("actors", "type query"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Post([]map[string]any{
		{"@type": "Actor", "@id": "Actor/hermes", "name": "hermes", "actor_type": "agent"},
		{"@type": "Actor", "@id": "Actor/jamie", "name": "jamie", "actor_type": "human"},
	}, "tester", "typed actors", false); err != nil {
		t.Fatal(err)
	}
	// The type query: bind the data property, unify with the typed constant
	// (the woqlAtAfter pattern — a Value variable bound by Triple, compared
	// as a typed DataValue).
	bindings, err := c.Woql(woqlAnd(
		woqlTriple(woqlNodeVar("A"), woqlNodeConst("rdf:type"), woqlNodeConst("@schema:Actor")),
		woqlTriple(woqlNodeVar("A"), woqlNodeConst("actor_type"), woqlValueVar("T")),
		woqlEquals(woqlDataVar("T"), woqlDataValue("xsd:string", "human")),
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || woqlNodeString(bindings[0]["A"]) != "Actor/jamie" {
		t.Fatalf("actor_type=human query must hit exactly Actor/jamie: %+v", bindings)
	}
}

// --- clone-rehearsal gate (env-gated; Task 18g) -------------------------------
//
// The live-migration rehearsal runs this against a FRESH CLONE of
// admin/agentlog after `aglog migrate 001` + `002`:
//
//	AGLOG_REHEARSAL_DB=admin/<clone> go test ./internal/ -run TestRehearsalGate -v
//
// It asserts the two convergence gates: the migrated clone's schema equals
// SchemaDocs() exactly (the verbose dry-run schema is the same listing), and
// the MigrationRecords cover the registry. Skipped otherwise — never part of
// the normal suite.
func TestRehearsalGate(t *testing.T) {
	db := os.Getenv("AGLOG_REHEARSAL_DB")
	if db == "" {
		t.Skip("rehearsal gate: set AGLOG_REHEARSAL_DB=admin/<clone> to run")
	}
	cfg := LoadConfig()
	cfg.DB = db
	c := NewClient(cfg)
	schema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	if !schemaDocsEqual(schema, SchemaDocs()) {
		t.Fatalf("migrated clone schema != SchemaDocs():\nclone:    %s\nexpected: %s",
			canonicalDocs(schema), canonicalDocs(SchemaDocs()))
	}
	recs, err := AppliedMigrations(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if !recs[m.ID] {
			t.Fatalf("migration %s missing from the clone's records: %v", m.ID, recs)
		}
	}
	t.Logf("rehearsal gate PASS: schema == SchemaDocs(), records = %v", recs)
}

// --- session start --actor (live) -------------------------------------------------

func TestSessionStartActorFlags(t *testing.T) {
	setupCmdDB(t)
	// --actor replaces --agent; default --actor-type agent.
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Actor Session"}); err != nil {
		t.Fatal(err)
	}
	st, found, err := ReadState()
	if err != nil || !found {
		t.Fatalf("state not written: %v %v", found, err)
	}
	if st.Actor != "hermes" {
		t.Fatalf("state must carry the actor name: %+v", st)
	}
	c := NewClient(LoadConfig())
	sess, _, _ := c.GetOne(st.SessionID)
	if str(sess, "actor") != "Actor/hermes" {
		t.Fatalf("session must link actor: %v", sess)
	}
	hermes, _, _ := c.GetOne("Actor/hermes")
	if str(hermes, "actor_type") != "agent" {
		t.Fatalf("default actor_type must be agent: %v", hermes)
	}

	// --actor-type human: the whitelist value lands on the actor.
	if err := CmdSession([]string{"start", "--actor", "jamie", "--actor-type", "human",
		"--project", "Actor Session"}); err != nil {
		t.Fatal(err)
	}
	jamie, found, _ := c.GetOne("Actor/jamie")
	if !found || str(jamie, "actor_type") != "human" {
		t.Fatalf("human actor: %v", jamie)
	}

	// Invalid --actor-type fails BEFORE the DB (the --outcome pattern).
	before, _ := c.Actors()
	err = CmdSession([]string{"start", "--actor", "bogus", "--actor-type", "robot", "--project", "Nope"})
	if err == nil || !strings.Contains(err.Error(), "actor_type") || !strings.Contains(err.Error(), "robot") {
		t.Fatalf("invalid --actor-type must fail naming the value and whitelist, got: %v", err)
	}
	after, _ := c.Actors()
	if len(after) != len(before) {
		t.Fatalf("invalid actor-type must not write (fail-before-DB): %d -> %d", len(before), len(after))
	}
	sessions, _ := c.Sessions()
	for _, s := range sessions {
		if s.ProjectID() == "Project/nope" {
			t.Fatal("invalid actor-type must not have started a session")
		}
	}

	// Missing --actor is a usage error.
	if err := CmdSession([]string{"start", "--project", "No Actor"}); err == nil {
		t.Fatal("session start without --actor must fail")
	}
}

// --- log --actor (live) -------------------------------------------------------------

func TestLogActorFlag(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Actor Log"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())

	// No --actor: the activity carries actors=[session.actor] EXPLICITLY —
	// every stored activity is self-describing.
	if err := CmdLog([]string{"--kind", "investigate", "--summary", "default actor"}); err != nil {
		t.Fatal(err)
	}
	acts, err := c.Activities()
	if err != nil || len(acts) != 1 {
		t.Fatalf("activities: %v %v", acts, err)
	}
	if got := acts[0].Actors(); len(got) != 1 || got[0] != "Actor/hermes" {
		t.Fatalf("default actors must be written explicitly, got %v", got)
	}

	// Deviating attribution: --actor jamie:human at log time.
	if err := CmdLog([]string{"--kind", "decide", "--summary", "pair decision",
		"--actor", "jamie:human"}); err != nil {
		t.Fatal(err)
	}
	acts, _ = c.Activities()
	if len(acts) != 2 {
		t.Fatalf("second activity missing: %d", len(acts))
	}
	deviant := acts[1]
	if got := deviant.Actors(); len(got) != 1 || got[0] != "Actor/jamie" {
		t.Fatalf("deviating activity actors: %v", got)
	}

	// Bare existing name resolves; bare unknown is a usage error, and
	// nothing is recorded on the refusal.
	before, _ := c.Activities()
	if err := CmdLog([]string{"--kind", "verify", "--summary", "by jamie", "--actor", "jamie"}); err != nil {
		t.Fatalf("bare existing actor must resolve: %v", err)
	}
	err = CmdLog([]string{"--kind", "verify", "--summary", "ghost", "--actor", "ghost"})
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("bare unknown actor must error naming it, got: %v", err)
	}
	after, _ := c.Activities()
	if len(after) != len(before)+1 {
		t.Fatalf("refused log must not record: %d -> %d", len(before), len(after))
	}

	// Repeatable pair set.
	if err := CmdLog([]string{"--kind", "implement", "--summary", "pair work",
		"--actor", "hermes", "--actor", "jamie:human"}); err != nil {
		t.Fatal(err)
	}
	acts, _ = c.Activities()
	last := acts[len(acts)-1]
	if got := last.Actors(); len(got) != 2 || got[0] != "Actor/hermes" || got[1] != "Actor/jamie" {
		t.Fatalf("repeatable --actor set: %v", got)
	}
}
