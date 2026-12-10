package internal

// Actor identity & tenancy (migration 006) — the red-first test home.
//
// Two schema extensions (user-directed 2026-12-03, sequenced ahead of the
// permissions model):
//   - identity handles: Actor.identities Set<IdentityEntry> — each entry a
//     handle + the context it belongs to (GitHub login, local username,
//     PennKey, model name, ...). `name` stays the display label; the
//     identity set is the RESOLUTION surface — a write declaring ANY known
//     handle attaches to the SAME actor node (one node per person).
//   - agent tenancy: Actor.operated_by Optional<Actor> — "agent X of user
//     A" ≠ "agent X of user B". Owned agent ids are owner-qualified
//     (Actor/<owner-slug>/<agent-slug>), minted once and never re-derived;
//     the same-named agent under different owners upserts to DIFFERENT
//     nodes. The tenant-less Actor/hermes of the dogfood DB is adopted by
//     an explicit operator move (AGLOG_ADOPT_OWNER at migrate time, or
//     `aglog actor adopt` — the same state-checked step).

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// --- canonical schema (pure) ---------------------------------------------------

// TestSchemaIdentityTenancyDocs pins the canonical wire shape of migration
// 006: the IdentityEntry class (UuidV7-keyed — deterministic caller ids
// allowed; handle REQUIRED xsd:string, context Optional xsd:string) and the
// two Actor properties. IdentityEntry deliberately does NOT copy NameEntry's
// valid_from/valid_to: a handle is a context-labeled alias, not a historical
// interval — a handle is current whenever the actor uses it; retiring one is
// a delete edge, not an interval close. No embedding (the thin-type rule).
func TestSchemaIdentityTenancyDocs(t *testing.T) {
	var entry, actor map[string]any
	for _, d := range SchemaDocs() {
		switch idOf(d) {
		case "IdentityEntry":
			entry = d
		case "Actor":
			actor = d
		}
	}
	if entry == nil {
		t.Fatal("SchemaDocs must carry the IdentityEntry class")
	}
	if key, ok := entry["@key"].(map[string]any); !ok || key["@type"] != "UuidV7" {
		t.Fatalf("IdentityEntry must be UuidV7-keyed: %v", entry["@key"])
	}
	if entry["handle"] != "xsd:string" {
		t.Fatalf("handle must be a required xsd:string: %v", entry["handle"])
	}
	if ctx, ok := entry["context"].(map[string]any); !ok ||
		ctx["@type"] != "Optional" || ctx["@class"] != "xsd:string" {
		t.Fatalf("context must be Optional xsd:string: %v", entry["context"])
	}
	if _, ok := entry["valid_from"]; ok {
		t.Fatal("IdentityEntry must NOT carry valid_from — handles are not intervals")
	}
	if _, ok := entry["valid_to"]; ok {
		t.Fatal("IdentityEntry must NOT carry valid_to — handles are not intervals")
	}
	if _, ok := entry["@metadata"]; ok {
		t.Fatal("IdentityEntry carries NO embedding (identifier-shaped identity data, not prose)")
	}
	if actor == nil {
		t.Fatal("SchemaDocs must carry the Actor class")
	}
	if ids, ok := actor["identities"].(map[string]any); !ok ||
		ids["@type"] != "Set" || ids["@class"] != "IdentityEntry" {
		t.Fatalf("Actor.identities must be Set<IdentityEntry>: %v", actor["identities"])
	}
	if ob, ok := actor["operated_by"].(map[string]any); !ok ||
		ob["@type"] != "Optional" || ob["@class"] != "Actor" {
		t.Fatalf("Actor.operated_by must be Optional<Actor>: %v", actor["operated_by"])
	}
}

// --- typed model wire (pure) ------------------------------------------------------

// TestModelActorIdentityRoundTrip pins the typed model: parseActor ingests
// identities (entry-id refs) + operated_by; Raw() emits them when set and
// omits them when empty (the wire stays additive); IdentityEntry owns its
// wire shape (handle always, context when set).
func TestModelActorIdentityRoundTrip(t *testing.T) {
	a := parseActor(map[string]any{"@id": "Actor/jamie/hermes", "@type": "Actor", "name": "hermes",
		"actor_type": "agent", "identities": []any{"IdentityEntry/e1"}, "operated_by": "Actor/jamie"})
	if a.OperatedBy() != "Actor/jamie" {
		t.Fatalf("operated_by: %q", a.OperatedBy())
	}
	if ids := a.Identities(); len(ids) != 1 || ids[0] != "IdentityEntry/e1" {
		t.Fatalf("identities: %v", ids)
	}
	raw := a.Raw()
	if raw["operated_by"] != "Actor/jamie" {
		t.Fatalf("Raw must emit operated_by when set: %v", raw)
	}
	if ids, ok := raw["identities"].([]string); !ok || len(ids) != 1 || ids[0] != "IdentityEntry/e1" {
		t.Fatalf("Raw must emit identities when set: %v", raw["identities"])
	}
	// The bare actor: the new fields stay OFF the wire (additive contract).
	bare := parseActor(map[string]any{"@id": "Actor/hermes", "@type": "Actor", "name": "hermes",
		"actor_type": "agent"})
	if br := bare.Raw(); br["operated_by"] != nil || br["identities"] != nil {
		t.Fatalf("Raw must omit empty identity fields: %v", br)
	}
	// IdentityEntry round-trip.
	e := parseIdentityEntry(map[string]any{"@id": "IdentityEntry/e1", "handle": "kj4tbt", "context": "github"})
	if e.Handle() != "kj4tbt" || e.Context() != "github" {
		t.Fatalf("entry: %+v", e)
	}
	if er := e.Raw(); er["handle"] != "kj4tbt" || er["context"] != "github" {
		t.Fatalf("entry Raw: %v", er)
	}
	noCtx := parseIdentityEntry(map[string]any{"@id": "IdentityEntry/e2", "handle": "glm"})
	if nr := noCtx.Raw(); nr["handle"] != "glm" || nr["context"] != nil {
		t.Fatalf("context must be omitted when unset: %v", nr)
	}
}

// --- deterministic id conventions (pure) --------------------------------------------

// TestActorIDConventions pins the id scheme: tenant-less ids stay
// Actor/<slug> (refusing slashes — the qualified form is owner/agent);
// owned agent ids are Actor/<owner-slug>/<agent-slug> derived from the
// OWNER NODE id (never from the declared handle, so jamie/hermes and a
// handle-declared owner mint the SAME id); IdentityEntry ids are
// deterministic over (actor, handle, context) — the NameEntryID convention.
func TestActorIDConventions(t *testing.T) {
	if id, err := ActorID("Jamie T."); err != nil || id != "Actor/jamie-t" {
		t.Fatalf("ActorID: %q %v", id, err)
	}
	if _, err := ActorID("!!!"); err == nil {
		t.Fatal("a name with no letters or digits must be refused")
	}
	if _, err := ActorID("jamie/hermes"); err == nil {
		t.Fatal("a tenant-less actor name must refuse the slash — the qualified form is owner/agent")
	}
	if id, err := OwnedActorID("Actor/jamie", "Hermes 2"); err != nil || id != "Actor/jamie/hermes-2" {
		t.Fatalf("OwnedActorID: %q %v", id, err)
	}
	for _, bad := range []string{"", "Actor/", "Actor/jamie/hermes"} {
		if _, err := OwnedActorID(bad, "hermes"); err == nil {
			t.Fatalf("owner %q must be refused (a human owner is a tenant-less Actor/<slug>)", bad)
		}
	}
	id := IdentityEntryID("Actor/jamie", "kj4tbt", "github")
	if !strings.HasPrefix(id, "IdentityEntry/") {
		t.Fatalf("entry id: %q", id)
	}
	if IdentityEntryID("Actor/jamie", "kj4tbt", "github") != id {
		t.Fatal("entry ids must be deterministic")
	}
	if IdentityEntryID("Actor/jamie", "kj4tbt", "") == id {
		t.Fatal("the context is part of the entry identity")
	}
	if IdentityEntryID("Actor/sam", "kj4tbt", "github") == id {
		t.Fatal("the actor is part of the entry identity")
	}
}

// --- graph emission (pure) -----------------------------------------------------------

// TestGraphActorIdentityFields pins the /graph node payload for actors:
// identities materialize onto the Actor node (handle + context — the
// inspector's identity display), operated_by renders BOTH as a node field
// and as the 16th link.rel; a bare actor node omits both (additive wire);
// entry references without documents are skipped (the buildProjectsList
// unmaterialized-ref precedent).
func TestGraphActorIdentityFields(t *testing.T) {
	actors := []Actor{
		parseActor(map[string]any{"@id": "Actor/hermes", "name": "hermes", "actor_type": "agent",
			"identities": []any{"IdentityEntry/e1", "IdentityEntry/missing"}, "operated_by": "Actor/jamie"}),
		parseActor(map[string]any{"@id": "Actor/jamie", "name": "jamie", "actor_type": "human",
			"identities": []any{"IdentityEntry/e2"}}),
		parseActor(map[string]any{"@id": "Actor/solo", "name": "solo", "actor_type": "automation"}),
	}
	entries := []IdentityEntry{
		parseIdentityEntry(map[string]any{"@id": "IdentityEntry/e1", "handle": "glm", "context": "model"}),
		parseIdentityEntry(map[string]any{"@id": "IdentityEntry/e2", "handle": "kj4tbt", "context": "github"}),
	}
	g := BuildGraph(actors, nil, nil, nil, nil, nil, nil, nil, entries)
	nodes := map[string]Node{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
	}
	h := nodes["Actor/hermes"]
	if h.OperatedBy != "Actor/jamie" {
		t.Fatalf("hermes operated_by: %+v", h)
	}
	if len(h.Identities) != 1 || h.Identities[0].Handle != "glm" || h.Identities[0].Context != "model" {
		t.Fatalf("hermes identities (the dangling ref skipped): %+v", h.Identities)
	}
	j := nodes["Actor/jamie"]
	if j.OperatedBy != "" {
		t.Fatalf("jamie must carry no operated_by: %+v", j)
	}
	if len(j.Identities) != 1 || j.Identities[0].Handle != "kj4tbt" {
		t.Fatalf("jamie identities: %+v", j.Identities)
	}
	sawLink := false
	for _, l := range g.Links {
		if l.Rel == "operated_by" && l.Source == "Actor/hermes" && l.Target == "Actor/jamie" {
			sawLink = true
		}
	}
	if !sawLink {
		t.Fatalf("operated_by must render as a link (16th rel): %+v", g.Links)
	}
	// omitempty: a bare actor node keeps the fields off the wire.
	solo, err := json.Marshal(nodes["Actor/solo"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(solo), "operated_by") || strings.Contains(string(solo), "identities") {
		t.Fatalf("bare actor node must omit the identity fields: %s", solo)
	}
}

// --- any-handle resolution (live) ------------------------------------------------------

// TestActorAnyHandleResolution pins the write-path any-handle rule: after
// `aglog actor identity` declares a handle, a write declaring that handle —
// in ANY case — attaches to the SAME actor node (no second node minted),
// and the handle carries its context into /graph. Re-declaring is a no-op
// (deterministic entry id + Set edge). An unknown bare handle still refuses
// before any write.
func TestActorAnyHandleResolution(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Handle Resolve"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "decide", "--summary", "jamie joins", "--actor", "jamie:human"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdActor([]string{"identity", "--actor", "jamie", "--handle", "kj4tbt", "--context", "github"}); err != nil {
		t.Fatal(err)
	}
	before, _ := c.Actors()
	// The declared handle resolves — case-insensitively (Slugify's casefold
	// collapse, the id convention) — to the one existing node.
	if err := CmdLog([]string{"--kind", "verify", "--summary", "handle attribution",
		"--actor", "KJ4TBT"}); err != nil {
		t.Fatalf("a write declaring any known handle must resolve: %v", err)
	}
	acts, _ := c.Activities()
	last := acts[len(acts)-1]
	if got := last.Actors(); len(got) != 1 || got[0] != "Actor/jamie" {
		t.Fatalf("handle declaration must attach to Actor/jamie, got %v", got)
	}
	after, _ := c.Actors()
	if len(after) != len(before) {
		t.Fatalf("the handle write may mint nothing beyond the declared actor: %d -> %d", len(before), len(after))
	}
	// Re-declare: deterministic id + Set edge → no growth.
	if err := CmdActor([]string{"identity", "--actor", "Actor/jamie", "--handle", "kj4tbt", "--context", "github"}); err != nil {
		t.Fatalf("re-declare by id must resolve: %v", err)
	}
	entries, _ := c.IdentityEntries()
	if len(entries) != 1 {
		t.Fatalf("re-declaring a handle must be a no-op, got %d entries", len(entries))
	}
	// The handle materializes on the /graph node with its context.
	g, err := FetchGraph(c, GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var saw bool
	for _, n := range g.Nodes {
		if n.ID == "Actor/jamie" {
			saw = true
			if len(n.Identities) != 1 || n.Identities[0].Handle != "kj4tbt" || n.Identities[0].Context != "github" {
				t.Fatalf("graph must materialize the identity with its context: %+v", n.Identities)
			}
		}
	}
	if !saw {
		t.Fatal("Actor/jamie missing from the graph")
	}
	// An unknown bare handle still refuses (the type-segment rule) and
	// writes nothing.
	nBefore, _ := c.Activities()
	if err := CmdLog([]string{"--kind", "verify", "--summary", "ghost", "--actor", "ghost"}); err == nil ||
		!strings.Contains(err.Error(), "ghost") {
		t.Fatalf("unknown bare actor must refuse naming it, got: %v", err)
	}
	nAfter, _ := c.Activities()
	if len(nAfter) != len(nBefore) {
		t.Fatalf("refused write must record nothing: %d -> %d", len(nBefore), len(nAfter))
	}
}

// TestActorHandleCollision pins the collision rule: two DISTINCT actors
// carrying slug-equal handles make the declaration AMBIGUOUS — the write
// refuses listing both candidates, before any write. (The same actor
// carrying the same handle in two contexts is fine — it is one node.)
func TestActorHandleCollision(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Handle Collision"}); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"jamie:human", "casey:human"} {
		if err := CmdLog([]string{"--kind", "decide", "--summary", who, "--actor", who}); err != nil {
			t.Fatal(err)
		}
	}
	if err := CmdActor([]string{"identity", "--actor", "jamie", "--handle", "shared", "--context", "github"}); err != nil {
		t.Fatal(err)
	}
	// "Shared" slugifies to the same handle — a second, distinct actor.
	if err := CmdActor([]string{"identity", "--actor", "casey", "--handle", "Shared", "--context", "local"}); err != nil {
		t.Fatal(err)
	}
	nBefore, _ := c.Activities()
	err := CmdLog([]string{"--kind", "verify", "--summary", "ambiguous", "--actor", "shared"})
	if err == nil || !strings.Contains(err.Error(), "Actor/jamie") || !strings.Contains(err.Error(), "Actor/casey") {
		t.Fatalf("a handle owned by two actors must refuse listing both, got: %v", err)
	}
	nAfter, _ := c.Activities()
	if len(nAfter) != len(nBefore) {
		t.Fatalf("ambiguous declaration must write nothing: %d -> %d", len(nBefore), len(nAfter))
	}
}

// --- agent tenancy (live) ----------------------------------------------------------------

// TestActorTenancyUpsertSplit pins the tenancy rule: the owner-qualified
// form mints the owned id Actor/<owner-slug>/<agent-slug> with operated_by
// → the human owner (existence-checked, human-checked); the same-named
// agent under a different owner is a DIFFERENT node; re-declaration
// upserts onto the SAME node (bare or typed); a typo'd owner and a
// non-human owner are refused before any write.
func TestActorTenancyUpsertSplit(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Tenancy"}); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"jamie:human", "sam:human"} {
		if err := CmdLog([]string{"--kind", "decide", "--summary", who, "--actor", who}); err != nil {
			t.Fatal(err)
		}
	}
	// jamie's handle resolves the owner node; the id is derived from the
	// owner NODE (Actor/jamie), never from the declared handle.
	if err := CmdActor([]string{"identity", "--actor", "jamie", "--handle", "jj", "--context", "local"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "implement", "--summary", "jamie's hermes",
		"--actor", "jj/hermes:agent"}); err != nil {
		t.Fatalf("a handle-declared owner must resolve: %v", err)
	}
	if err := CmdLog([]string{"--kind", "implement", "--summary", "sam's hermes",
		"--actor", "sam/hermes:agent"}); err != nil {
		t.Fatal(err)
	}
	ja, found, _ := c.GetOne("Actor/jamie/hermes")
	if !found {
		t.Fatal("jamie's hermes must exist at the owner-qualified id")
	}
	if str(ja, "name") != "hermes" || str(ja, "actor_type") != "agent" || str(ja, "operated_by") != "Actor/jamie" {
		t.Fatalf("owned agent doc: %v", ja)
	}
	sa, found, _ := c.GetOne("Actor/sam/hermes")
	if !found || str(sa, "operated_by") != "Actor/sam" {
		t.Fatalf("sam's hermes must be a DISTINCT node with its own owner: %v", sa)
	}
	// Upsert: re-declaring (bare or typed) attaches to the same node.
	before, _ := c.Actors()
	if err := CmdLog([]string{"--kind", "verify", "--summary", "again", "--actor", "jamie/hermes"}); err != nil {
		t.Fatalf("the bare owner-qualified form must resolve the owned node: %v", err)
	}
	if err := CmdLog([]string{"--kind", "verify", "--summary", "typed again", "--actor", "jamie/hermes:agent"}); err != nil {
		t.Fatalf("the typed owner-qualified form must upsert the owned node: %v", err)
	}
	after, _ := c.Actors()
	if len(after) != len(before) {
		t.Fatalf("re-declaration must upsert, never mint: %d -> %d", len(before), len(after))
	}
	acts, _ := c.Activities()
	last := acts[len(acts)-1]
	if got := last.Actors(); len(got) != 1 || got[0] != "Actor/jamie/hermes" {
		t.Fatalf("the upsert must attach to Actor/jamie/hermes, got %v", got)
	}
	// A typo'd owner refuses (the owner must exist) before any write.
	nBefore, _ := c.Activities()
	if err := CmdLog([]string{"--kind", "verify", "--summary", "x", "--actor", "ghost/hermes:agent"}); err == nil ||
		!strings.Contains(err.Error(), "ghost") {
		t.Fatalf("an unknown owner must refuse naming it, got: %v", err)
	}
	// A non-human owner refuses: operated_by points at the human whose
	// context the agent runs in.
	if err := CmdLog([]string{"--kind", "verify", "--summary", "x", "--actor", "hermes/glm:agent"}); err == nil ||
		!strings.Contains(err.Error(), "human") {
		t.Fatalf("an agent owner must refuse naming the human rule, got: %v", err)
	}
	// A malformed qualified form refuses instead of slug-collapsing.
	if err := CmdLog([]string{"--kind", "verify", "--summary", "x", "--actor", "a/b/c:agent"}); err == nil {
		t.Fatal("a multi-slash actor name must refuse")
	}
	nAfter, _ := c.Activities()
	if len(nAfter) != len(nBefore) {
		t.Fatalf("refused writes must record nothing: %d -> %d", len(nBefore), len(nAfter))
	}
}

// --- migration 006 (live) ------------------------------------------------------------------

// legacyCorpus posts the pre-18g fixture corpus into c's database (the
// TestInitEqualsMigrateToHead DB-B shape): one Agent (hermes — the
// tenant-less world migration 006's adoption targets), one project, one
// session, one activity. legacyTestDB creates its OWN database; the 006
// tests own theirs, so they seed inline.
func legacyCorpus(t *testing.T, c *Client) {
	t.Helper()
	if _, err := c.Post([]map[string]any{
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
}

// TestMigration006IdentityTenancy walks the full registry onto a legacy
// (pre-18g) database with the 006 step exercised honestly: dry-run first —
// a pure native-op migration, so the returned post-migration schema MUST
// equal SchemaDocs() exactly (the rehearsal gate) with zero instance
// operations; then apply; the migrated schema equals the canonical docs
// (init ≡ migrate-to-head, pinned end-to-end by
// TestInitEqualsMigrateToHead); the record lands; a second Apply is a
// state-checked no-op; and WITHOUT AGLOG_ADOPT_OWNER the tenant-less
// Actor/hermes is deliberately NOT adopted (the adoption is an explicit
// operator move — deferred, never implicit).
func TestMigration006IdentityTenancy(t *testing.T) {
	db := fmt.Sprintf("aglog_m006_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", db)
	c := NewClient(LoadConfig())
	_ = c.DeleteDB()
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := c.CreateDB("legacy", "migration 006"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}
	legacyCorpus(t, c)
	for _, m := range migrations {
		if m.ID == "006" {
			continue
		}
		if err := m.Apply(c); err != nil {
			t.Fatalf("migrate %s: %v", m.ID, err)
		}
	}
	m006, ok := migrationByID("006")
	if !ok {
		t.Fatal("migration 006 must be registered")
	}
	res, err := m006.DryRun(c)
	if err != nil {
		t.Fatal(err)
	}
	if res.InstanceOperations != 0 {
		t.Fatalf("pure schema weakening must report zero instance operations, got %d", res.InstanceOperations)
	}
	if !schemaDocsEqual(res.PostSchema, SchemaDocs()) {
		t.Fatalf("dry-run post-schema != SchemaDocs():\ngot:  %s\nwant: %s",
			canonicalDocs(res.PostSchema), canonicalDocs(SchemaDocs()))
	}
	if err := m006.Apply(c); err != nil {
		t.Fatal(err)
	}
	schema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	if !schemaDocsEqual(schema, SchemaDocs()) {
		t.Fatalf("migrated schema != SchemaDocs():\ngot:  %s\nwant: %s",
			canonicalDocs(schema), canonicalDocs(SchemaDocs()))
	}
	recs, err := AppliedMigrations(c)
	if err != nil || !recs["006"] {
		t.Fatalf("migration 006 record missing: %v %v", recs, err)
	}
	// State-checked re-apply: full no-op, no error.
	if err := m006.Apply(c); err != nil {
		t.Fatalf("re-apply must be a state-checked no-op: %v", err)
	}
	hermes, found, _ := c.GetOne("Actor/hermes")
	if !found || str(hermes, "operated_by") != "" {
		t.Fatalf("without AGLOG_ADOPT_OWNER the adoption is deferred, got: %v", hermes)
	}
}

// TestMigration006AdoptionWithEnv pins the env-gated adoption riding the
// migration (the live run's shape): AGLOG_ADOPT_OWNER designates the
// adopting human; every tenant-less agent actor (the pre-tenancy world —
// Actor/hermes on the dogfood DB) gains operated_by → the owner, the owner
// is created as an explicit human when absent, and the step is idempotent
// (a re-run adopts nothing, errors nothing).
func TestMigration006AdoptionWithEnv(t *testing.T) {
	db := fmt.Sprintf("aglog_m006_adopt_%d", timeNowNanos())
	t.Setenv("AGLOG_DB", db)
	t.Setenv("AGLOG_ADOPT_OWNER", "jamie")
	c := NewClient(LoadConfig())
	_ = c.DeleteDB()
	t.Cleanup(func() { _ = c.DeleteDB() })
	if err := c.CreateDB("legacy", "migration 006 adoption"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(legacySchemaDocs()); err != nil {
		t.Fatal(err)
	}
	legacyCorpus(t, c)
	for _, m := range migrations {
		if err := m.Apply(c); err != nil {
			t.Fatalf("migrate %s: %v", m.ID, err)
		}
	}
	owner, found, _ := c.GetOne("Actor/jamie")
	if !found || str(owner, "actor_type") != "human" {
		t.Fatalf("the designated owner must exist as an explicit human: %v", owner)
	}
	hermes, found, _ := c.GetOne("Actor/hermes")
	if !found || str(hermes, "operated_by") != "Actor/jamie" {
		t.Fatalf("the tenant-less hermes must be adopted: %v", hermes)
	}
	// Idempotency: nothing tenant-less remains; a second run is a no-op.
	m006, _ := migrationByID("006")
	if err := m006.Apply(c); err != nil {
		t.Fatalf("adoption re-run must be a state-checked no-op: %v", err)
	}
}

// TestActorAdoptCommand pins the same adoption as the explicit operator
// command (the rehearsal/repair vehicle): adopts every tenant-less agent
// actor to the designated human owner, creates the owner when absent
// (explicit human provenance), and re-runs adopt nothing.
func TestActorAdoptCommand(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Adopt"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdActor([]string{"adopt", "--owner", "jamie"}); err != nil {
		t.Fatal(err)
	}
	owner, found, _ := c.GetOne("Actor/jamie")
	if !found || str(owner, "actor_type") != "human" {
		t.Fatalf("adopt must create the missing owner as an explicit human: %v", owner)
	}
	hermes, found, _ := c.GetOne("Actor/hermes")
	if !found || str(hermes, "operated_by") != "Actor/jamie" {
		t.Fatalf("adopt must attach operated_by: %v", hermes)
	}
	// Idempotent: the second run adopts nothing and errors nothing.
	if err := CmdActor([]string{"adopt", "--owner", "jamie"}); err != nil {
		t.Fatalf("re-adopt must be a no-op: %v", err)
	}
	// The adoption renders in /graph (node field + link).
	g, err := FetchGraph(c, GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var node, link bool
	for _, n := range g.Nodes {
		if n.ID == "Actor/hermes" && n.OperatedBy == "Actor/jamie" {
			node = true
		}
	}
	for _, l := range g.Links {
		if l.Rel == "operated_by" && l.Source == "Actor/hermes" && l.Target == "Actor/jamie" {
			link = true
		}
	}
	if !node || !link {
		t.Fatalf("the adoption must render in /graph: node=%v link=%v", node, link)
	}
}

// --- daemon emission (live) -----------------------------------------------------------------

// TestServeGraphActorIdentity pins the Desktop API surface (spec §3.2):
// /graph emits the actor identity fields the client inspector renders —
// identities with their contexts and operated_by when set — as node
// fields plus the operated_by link. (/projects already materializes its
// own identity history — names, migration 005; /doc is raw passthrough.)
func TestServeGraphActorIdentity(t *testing.T) {
	ts := serveSetup(t)
	c := NewClient(LoadConfig())
	if err := CmdActor([]string{"identity", "--actor", "hermes", "--handle", "glm", "--context", "model"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "decide", "--summary", "owner seed", "--actor", "jamie:human"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdActor([]string{"adopt", "--owner", "jamie"}); err != nil {
		t.Fatal(err)
	}
	code, body := httpBody(t, ts.URL+"/api/v1/graph?days=0")
	if code != 200 {
		t.Fatalf("graph: %d %s", code, body)
	}
	for _, want := range []string{`"handle": "glm"`, `"context": "model"`,
		`"operated_by": "Actor/jamie"`, `"rel": "operated_by"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("graph payload must carry %s: %s", want, body)
		}
	}
	_ = c
}

// The recovery hints in actor.go's not-found errors must name a log kind the
// verb accepts — `--kind note` was rejected by the --kind whitelist (the seed
// idiom for minting an actor via their first attributed activity is
// `--kind decide`, as TestActorAdoptCommand uses). Both sites share the same
// hint text: the identity-attach refusal and resolveOwnerID's missing-owner
// refusal on owned-agent declarations (the remint path has its own hint-less
// validation message).
func TestActorRecoveryHintsNameAllowedKind(t *testing.T) {
	setupCmdDB(t)
	err := actorIdentityCmd([]string{"--actor", "ghost", "--handle", "gh"})
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("missing actor must be refused, got %v", err)
	}
	if !strings.Contains(err.Error(), "--kind decide") {
		t.Fatalf("identity recovery hint must name a log kind the verb accepts (--kind decide), got %v", err)
	}
	c := NewClient(LoadConfig())
	if _, err := resolveOwnerID(c, "ghost"); err == nil ||
		!strings.Contains(err.Error(), "--kind decide") {
		t.Fatalf("owner recovery hint must name a log kind the verb accepts (--kind decide), got %v", err)
	}
}
