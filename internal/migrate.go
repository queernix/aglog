package internal

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

// Schema-migration framework (Task 18g). Breaking schema changes go through
// the engine's native migration surface (POST /api/migration, 12.1.0-rc3):
// MoveClass / CreateClassProperty / MoveClassProperty land in ONE atomic
// commit recorded in the ValidCommit, and WOQL is used only where the
// engine can't express the change (join-shaped backfills). The hand-rolled
// AddTriple schema-surgery path is gone — AddTriple has no schema-graph
// parameter.

// actorTypes is the fixed Actor.actor_type vocabulary (alphabetical for
// deterministic error messages). CLI-whitelisted at session start and at
// actor creation, the --outcome pattern: fail before any write.
var actorTypes = []string{"agent", "automation", "human"}

// actorTypeAllowed reports whether t is a valid actor_type.
func actorTypeAllowed(t string) bool {
	for _, v := range actorTypes {
		if v == t {
			return true
		}
	}
	return false
}

func allowedActorTypes() string { return strings.Join(actorTypes, "|") }

// MigrationDryRun is the engine's verdict for one migration's operations:
// the instance/schema operation counts plus (verbose) the COMPLETE
// post-migration schema — the rehearsal gate input. Dry-run writes nothing.
type MigrationDryRun struct {
	InstanceOperations int
	SchemaOperations   int
	PostSchema         []map[string]any
}

// Migration is one versioned schema migration. The registry below is ordered
// and append-only: a released migration is never edited (fixes land as new
// migrations).
type Migration struct {
	ID          string
	Description string
	DryRun      func(c *Client) (MigrationDryRun, error)
	Apply       func(c *Client) error
}

// migrationOps001 is migration 001's native operation list (the exact shape
// proven live on 12.1.0-rc3 — see aglog-artifacts/review/18g-native-
// migration-probe/): Agent→Actor with the actor_type default backfill, and
// the session edge renamed in place. The default is a PLAIN STRING on rc3
// (the docs' typed Default shape is a 400).
var migrationOps001 = []map[string]any{
	{"@type": "MoveClass", "from": "Agent", "to": "Actor"},
	{"@type": "CreateClassProperty", "class": "Actor", "property": "actor_type",
		"type": "xsd:string", "default": "agent"},
	{"@type": "MoveClassProperty", "class": "Session", "from": "agent", "to": "actor"},
}

// migration001 agent-to-actor: one native /api/migration commit plus the
// MigrationRecord bootstrap (class create + own record). Each step checks
// current state first, so a partial failure re-applies as a no-op on the
// completed steps (the multi-commit resume rule).
const migration001Description = "agent-to-actor: MoveClass Agent→Actor, Actor.actor_type (default agent), Session.agent→Session.actor; bootstraps MigrationRecord"

var migration001 = Migration{
	ID:          "001",
	Description: migration001Description,
	DryRun: func(c *Client) (MigrationDryRun, error) {
		return c.MigrationDryRun(migrationOps001)
	},
	Apply: func(c *Client) error {
		// Step 1: the native migration commit — skipped when the Actor
		// class already exists (001 already landed, or the DB is at head).
		classes, err := c.schemaClassIDs()
		if err != nil {
			return err
		}
		if !classes["Actor"] {
			if err := c.ApplyMigration(migrationOps001, "aglog",
				"migration 001 agent-to-actor"); err != nil {
				return err
			}
		}
		// Step 2: bootstrap the MigrationRecord class (the first migration
		// creates it; init's ApplySchema also carries it, so the check is
		// state-based, not history-based).
		if !classes["MigrationRecord"] {
			if err := c.ensureMigrationRecordClass(); err != nil {
				return err
			}
		}
		// Step 3: the record — written only after all commits succeeded.
		return writeMigrationRecord(c, "001", migration001Description)
	},
}

// migrationOps002 is migration 002's native schema operation: the
// Activity.actors Set (rc3 Set properties are optional-on-insert, so this
// is pure weakening — the dry-run reports zero instance operations).
var migrationOps002 = []map[string]any{
	{"@type": "CreateClassProperty", "class": "Activity", "property": "actors",
		"type": map[string]any{"@type": "Set", "@class": "Actor"}},
}

// activityActorsBackfill is the WOQL join the engine cannot express as a
// native default (defaults are constants): every activity gains
// actors=[its session's actor]. One /api/woql transaction; idempotent
// (AddTriple of an existing Set edge inserts nothing and errors never).
func activityActorsBackfill() map[string]any {
	return woqlAnd(
		woqlTriple(woqlNodeVar("A"), woqlNodeConst("rdf:type"), woqlNodeConst("@schema:Activity")),
		woqlTriple(woqlNodeVar("A"), woqlNodeConst("session"), woqlValueVar("S")),
		woqlTriple(woqlNodeVar("S"), woqlNodeConst("actor"), woqlValueVar("P")),
		map[string]any{"@type": "AddTriple",
			"subject":   woqlNodeVar("A"),
			"predicate": woqlNodeConst("actors"),
			"object":    woqlValueVar("P")},
	)
}

// migration002 activity-actors: a native schema op, then the WOQL join
// backfill, then the record. Resume rule as for 001.
const migration002Description = "activity-actors: Activity.actors Set<Actor> (native schema op) + WOQL join backfill (actors = session's actor)"

var migration002 = Migration{
	ID:          "002",
	Description: migration002Description,
	DryRun: func(c *Client) (MigrationDryRun, error) {
		return c.MigrationDryRun(migrationOps002)
	},
	Apply: func(c *Client) error {
		// Step 1: the native schema op — skipped when Activity.actors is
		// already in the schema.
		schema, err := c.ListSchema()
		if err != nil {
			return err
		}
		var activity map[string]any
		for _, d := range schema {
			if typeOf(d) == "Class" && idOf(d) == "Activity" {
				activity = d
			}
		}
		if activity == nil {
			return errors.New("migration 002: Activity class not found")
		}
		if _, ok := activity["actors"]; !ok {
			if err := c.ApplyMigration(migrationOps002, "aglog",
				"migration 002 activity-actors (schema)"); err != nil {
				return err
			}
		}
		// Step 2: the join backfill. The state check IS the query —
		// AddTriple dedupes Set edges, so re-running fills only the
		// activities that lack their edge (inserts: 0 when complete).
		if err := c.WoqlUpdate(activityActorsBackfill(), "aglog",
			"migration 002 activity-actors (backfill: actors = session's actor)"); err != nil {
			return err
		}
		// Step 3: the record.
		return writeMigrationRecord(c, "002", migration002Description)
	},
}

// migrations is the ordered, append-only registry.
var migrations = []Migration{migration001, migration002}

// migrationByID resolves one registry entry.
func migrationByID(id string) (Migration, bool) {
	for _, m := range migrations {
		if m.ID == id {
			return m, true
		}
	}
	return Migration{}, false
}

// --- MigrationRecord plumbing ---------------------------------------------

// AppliedMigrations returns the set of applied migration ids (read from the
// MigrationRecord documents). Databases without the class report none —
// GET ?type=MigrationRecord returns an empty listing on rc3, probed.
func AppliedMigrations(c *Client) (map[string]bool, error) {
	docs, err := c.List("MigrationRecord")
	if err != nil {
		return nil, err
	}
	applied := map[string]bool{}
	for _, d := range docs {
		if typeOf(d) == "MigrationRecord" {
			applied[str(d, "id")] = true
		}
	}
	return applied, nil
}

// writeMigrationRecord pins one migration's record idempotently (the final
// commit of an Apply; also the init-side seed).
func writeMigrationRecord(c *Client, id, description string) error {
	docID := "MigrationRecord/" + id
	if _, found, err := c.GetOne(docID); err != nil {
		return err
	} else if found {
		return nil
	}
	_, err := c.Post([]map[string]any{{
		"@type": "MigrationRecord", "@id": docID,
		"id": id, "description": description, "applied_at": nowUTC(),
	}}, "aglog", "migration record "+id, false)
	if err != nil {
		// Lost a create race (concurrent seed): one re-read resolves it.
		if _, won := createRaceDoc(c, docID, err); !won {
			return err
		}
	}
	return nil
}

// SeedMigrationRecords writes the registry's records onto a database that is
// already at head — the fresh-init half of the init ≡ migrate-to-head
// invariant (fresh DBs carry no migration commits, so both paths must write
// the same records).
func SeedMigrationRecords(c *Client) error {
	for _, m := range migrations {
		if err := writeMigrationRecord(c, m.ID, m.Description); err != nil {
			return err
		}
	}
	return nil
}

// --- canonical schema comparison ------------------------------------------

// canonicalDoc renders one schema document as canonical JSON
// (encoding/json sorts map keys), so documents compare by content: []string
// and []any render identically, key order never matters.
func canonicalDoc(d map[string]any) string {
	b, err := json.Marshal(d)
	if err != nil {
		return fmt.Sprintf("%v", d)
	}
	return string(b)
}

// canonicalDocs renders a whole schema listing for failure output.
func canonicalDocs(docs []map[string]any) string {
	var b strings.Builder
	for _, d := range docs {
		if typeOf(d) == "Class" {
			fmt.Fprintf(&b, "%s\n", canonicalDoc(d))
		}
	}
	return b.String()
}

// schemaDocsEqual compares two schema listings by canonical class-doc
// content keyed by @id (the @context doc compares too). This is the
// init ≡ migrate-to-head gate and the verbose-dry-run rehearsal gate.
func schemaDocsEqual(a, b []map[string]any) bool {
	keyed := func(docs []map[string]any) map[string]string {
		out := map[string]string{}
		for _, d := range docs {
			k := idOf(d)
			if k == "" {
				k = "@context"
			}
			out[k] = canonicalDoc(d)
		}
		return out
	}
	ka, kb := keyed(a), keyed(b)
	if len(ka) != len(kb) {
		return false
	}
	for k, v := range ka {
		if kb[k] != v {
			return false
		}
	}
	return true
}

// --- actor resolution (shared by CLI log and MCP aglog_log) -----------------

// actorSpec is one parsed --actor value: name, plus an explicit type when
// the caller wrote name:type.
type actorSpec struct {
	name      string
	actorType string
	hasType   bool
}

// parseActorSpec parses one --actor value: bare "name" (resolves only a
// pre-existing actor) or "name:type" (may create the actor with explicit
// provenance). Type values are whitelisted here — fail before any write.
func parseActorSpec(spec string) (actorSpec, error) {
	name, typ, found := strings.Cut(spec, ":")
	name = strings.TrimSpace(name)
	if name == "" {
		return actorSpec{}, fmt.Errorf("--actor requires a name (usage: --actor name[:type])")
	}
	if !found {
		return actorSpec{name: name}, nil
	}
	typ = strings.TrimSpace(typ)
	if !actorTypeAllowed(typ) {
		return actorSpec{}, fmt.Errorf("unknown actor_type %q for actor %q (allowed: %s)",
			typ, name, allowedActorTypes())
	}
	return actorSpec{name: name, actorType: typ, hasType: true}, nil
}

// resolveActivityActors resolves the Activity.actors set for one log entry
// (the CLI --actor semantics, Task 18g amended):
//   - no specs: [session.actor] resolved at write time (every stored
//     activity is self-describing; the empty set is never written),
//   - bare name: resolves ONLY a pre-existing actor (existence-checked),
//   - name:type: creates the actor when absent with explicit provenance —
//     a NEW actor without a type is a usage error, never a wrong default.
//
// An existing actor keeps its stored actor_type (the actor node is the
// identity; the type segment matters at creation). b is the write batch
// collecting the event's documents: a created actor rides the event's ONE
// commit instead of its own; nil falls back to EnsureActor (single-use
// paths).
func resolveActivityActors(c *Client, specs []string, sessionID string, b *writeBatch) ([]string, error) {
	if len(specs) == 0 {
		doc, found, err := c.GetOne(sessionID)
		if err != nil {
			return nil, err
		}
		if !found || typeOf(doc) != "Session" {
			return nil, errSessionNotFound(sessionID)
		}
		primary := str(doc, "actor")
		if primary == "" {
			return nil, fmt.Errorf("session %s has no actor edge", sessionID)
		}
		return []string{primary}, nil
	}
	parsed := make([]actorSpec, 0, len(specs))
	for _, s := range specs {
		p, err := parseActorSpec(s)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, p)
	}
	ids := make([]string, 0, len(parsed))
	for _, p := range parsed {
		id := "Actor/" + Slugify(p.name)
		_, found, err := c.GetOne(id)
		if err != nil {
			return nil, err
		}
		if !found {
			if !p.hasType {
				// A bare name resolves ONLY a pre-existing actor — creating
				// one without a type would write provenance by omission.
				return nil, fmt.Errorf("actor %q not found (a new actor requires a type segment: --actor %s:%s)",
					p.name, p.name, allowedActorTypes())
			}
			if b != nil {
				if _, err = b.addActor(p.name, p.actorType); err != nil {
					return nil, err
				}
			} else if _, err = EnsureActor(c, p.name, p.actorType); err != nil {
				return nil, err
			}
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// EnsureActor returns the Actor id, creating the document when absent with
// an EXPLICIT actor_type (provenance is never written by omission; callers
// whitelist the value — actorTypes). An existing actor is returned as-is:
// the node is the identity, and its stored type is stable provenance.
func EnsureActor(c *Client, name, actorType string) (string, error) {
	id := "Actor/" + Slugify(name)
	_, found, err := c.GetOne(id)
	if err != nil {
		return "", err
	}
	if !found {
		if _, err := c.Post([]map[string]any{{"@type": "Actor", "@id": id, "name": name,
			"actor_type": actorType}}, "aglog", "ensure actor "+name, false); err != nil {
			if _, won := createRaceDoc(c, id, err); !won {
				return "", err
			}
		}
	}
	return id, nil
}

// --- CLI ---------------------------------------------------------------------

// CmdMigrate dispatches `aglog migrate list|<id>`.
func CmdMigrate(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: aglog migrate list | aglog migrate <id> [--dry-run]")
	}
	c := NewClient(LoadConfig())
	switch args[0] {
	case "list":
		if len(args) > 1 {
			return errors.New("usage: aglog migrate list")
		}
		return migrateList(c)
	default:
		// The id is the first argument (flag.Parse stops at the first
		// positional, so the flags are parsed from the remainder).
		fs := flag.NewFlagSet("migrate "+args[0], flag.ExitOnError)
		dryRun := fs.Bool("dry-run", false, "print the engine's operation counts + post-migration schema; write nothing")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("usage: aglog migrate %s [--dry-run]", args[0])
		}
		return migrateApply(c, args[0], *dryRun)
	}
}

// migrateList prints the registry against the applied set.
func migrateList(c *Client) error {
	applied, err := AppliedMigrations(c)
	if err != nil {
		return err
	}
	for _, m := range migrations {
		state := "pending"
		if applied[m.ID] {
			state = "applied"
		}
		fmt.Printf("%s  %-9s  %s\n", m.ID, state, m.Description)
	}
	return nil
}

// migrateApply runs (or previews) one migration.
func migrateApply(c *Client, id string, dryRun bool) error {
	m, ok := migrationByID(id)
	if !ok {
		var known []string
		for _, mm := range migrations {
			known = append(known, mm.ID)
		}
		return fmt.Errorf("unknown migration %q (known: %s)", id, strings.Join(known, ", "))
	}
	if dryRun {
		res, err := m.DryRun(c)
		if err != nil {
			return err
		}
		fmt.Printf("migration %s %s — dry-run (writes nothing)\n", m.ID, m.Description)
		fmt.Printf("instance_operations: %d\n", res.InstanceOperations)
		fmt.Printf("schema_operations: %d\n", res.SchemaOperations)
		fmt.Printf("post-migration schema:\n")
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res.PostSchema)
	}
	applied, err := AppliedMigrations(c)
	if err != nil {
		return err
	}
	if applied[m.ID] {
		// Re-apply after full success = a no-op error (the registry is
		// append-only; revert is a new migration).
		return fmt.Errorf("migration %s already applied (no-op); migrations are append-only — fix-forward with a new migration", m.ID)
	}
	// Registry order: a migration applies only after every EARLIER entry
	// has landed (per the DB's MigrationRecords). Without this check an
	// out-of-order apply fails deep in the engine with a raw
	// api:SchemaCheckFailure instead of intent.
	for _, prev := range migrations {
		if prev.ID == m.ID {
			break
		}
		if !applied[prev.ID] {
			return fmt.Errorf("apply migration %s first: %s", prev.ID, prev.Description)
		}
	}
	if err := m.Apply(c); err != nil {
		return err
	}
	fmt.Printf("applied %s (%s)\n", m.ID, m.Description)
	return nil
}
