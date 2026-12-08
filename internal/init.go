package internal

import (
	"flag"
	"fmt"
)

// CmdInit creates the database (when missing) and applies the schema.
// Idempotent. Also seeds the registry's MigrationRecords — fresh databases
// carry no migration commits, so both paths to head (init, migrate-to-head)
// must write the same records (Task 18g convergence invariant).
func CmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	_ = fs.Parse(args)

	c := NewClient(LoadConfig())
	if !c.Ping() {
		return fmt.Errorf("TerminusDB not reachable at %s (docker compose up -d; env AGLOG_URL/AGLOG_KEY)", c.cfg.URL)
	}
	// Version-skew guard (Task 18g): a database whose schema still contains
	// the Agent class predates the actor model. PUTting the new-schema
	// classes onto unmigrated data would fail with raw engine errors (or,
	// worse, weaken) — refuse with intent instead. Only meaningful on an
	// existing database: a missing one is created below.
	if ok, err := c.DBExists(); err != nil {
		return err
	} else if ok {
		classes, err := c.schemaClassIDs()
		if err != nil {
			return err
		}
		if classes["Agent"] {
			return fmt.Errorf("database %s/%s still has the pre-actor schema (class Agent present) — run aglog migrate first (aglog migrate list)", c.cfg.Account, c.cfg.DB)
		}
		// Migration-007 gate: ApplySchema PUTs canonical head class docs and
		// SeedMigrationRecords writes MigrationRecord/007 unconditionally.
		// On an existing database that combination would bypass the
		// migration's honest-resume gate: a pre-007 schema would be
		// replaced instead of migrated, an already-007 schema with no
		// record would be rubber-stamped without the operator's
		// --accept-migrated-state acknowledgement, and an ambiguous or
		// wrong-shape schema could be overwritten. Classify the state
		// through the migration's own helpers and refuse anything that
		// is not either (a) a genuinely empty schema, or (b) canonical
		// 007 with its record already present.
		schema, err := c.ListSchema()
		if err != nil {
			return err
		}
		if err := checkExistingDB007Gate(c, schema); err != nil {
			return err
		}
	}
	if err := c.CreateDB("Agent Activity Graph", "Traceable, queryable log of agent work"); err != nil {
		return err
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		return err
	}
	if err := SeedMigrationRecords(c); err != nil {
		return err
	}
	// SchemaDocs also carries the @context document (vector-search config),
	// which is not a class — count real classes only.
	count := 0
	for _, d := range SchemaDocs() {
		if d["@type"] == "Class" {
			count++
		}
	}
	fmt.Printf("ok %s/%s (schema: %d classes)\n", c.cfg.Account, c.cfg.DB, count)
	return nil
}

// checkExistingDB007Gate is init's migration-007 honest-resume gate for an
// EXISTING database. It returns nil only when applying the canonical schema
// and seeding records is safe: the database schema is genuinely empty
// (a fresh/empty DB), or it is at canonical 007 with MigrationRecord/007
// already present. Every other state is refused BEFORE ApplySchema or
// SeedMigrationRecords, because that pair would replace class docs and
// write MigrationRecord/007 without the migration's verification.
//
// State classification is delegated to the migration's own helpers
// (schemaHas007, migration007OpsFor, verifyMigration007Applied) so init
// cannot drift from `aglog migrate 007`'s rules.
func checkExistingDB007Gate(c *Client, schema []map[string]any) error {
	artifact := schemaClass(schema, "Artifact")
	if artifact == nil {
		// No Artifact class: only a genuinely empty/fresh database may
		// take the ordinary CreateDB/ApplySchema/seed path. CreateDB mints
		// only the @context document, so any other schema document — a
		// Class, Enum, or other definition — proves this is an existing
		// non-empty schema. Applying the canonical docs and seeding records
		// would bypass the migration's gate too.
		for _, d := range schema {
			if typeOf(d) != "@context" {
				return fmt.Errorf("database %s/%s has an existing schema without the Artifact class — refusing to apply the canonical schema and seed migration records; run `aglog migrate 007` (or `aglog migrate list`) first", c.cfg.Account, c.cfg.DB)
			}
		}
		return nil
	}
	if schemaHas007(schema) {
		_, found, err := c.GetOne("MigrationRecord/007")
		if err != nil {
			return err
		}
		if found {
			return nil
		}
		// Canonical 007 without its record is the crash-resume state.
		// Applying the canonical docs and seeding records would
		// rubber-stamp locator preservation without the operator's
		// explicit acknowledgement — the exact hole migration 007's
		// honest-resume gate closes. Run the same verification
		// --accept-migrated-state runs so the refusal is informed, but
		// never write the record from init.
		if err := verifyMigration007Applied(c, nil); err != nil {
			return fmt.Errorf("database %s/%s has the canonical 007 schema but no MigrationRecord/007, and the already-migrated state does not verify: %v — refusing to record; inspect the Artifacts, then run `aglog migrate 007 --accept-migrated-state`", c.cfg.Account, c.cfg.DB, err)
		}
		return fmt.Errorf("database %s/%s has the canonical 007 schema but no MigrationRecord/007: %w", c.cfg.Account, c.cfg.DB, errMigration007StateUnproven)
	}
	// Not canonical: let the migration's planner classify it. Its errors
	// cover both path+locator, neither, and wrong type/cardinality; a
	// successful plan means the state is repairable by the migration
	// itself (pre-007, or a partially-applied 007) — either way init must
	// not apply the canonical docs and seed the record.
	ops, err := migration007OpsFor(schema)
	if err != nil {
		return fmt.Errorf("database %s/%s has an unexpected Artifact schema state — refusing to apply the canonical schema: %w", c.cfg.Account, c.cfg.DB, err)
	}
	if len(ops) > 0 {
		if _, hasPath := artifact["path"]; hasPath {
			return fmt.Errorf("database %s/%s has the pre-007 Artifact schema (path, no locator) — run `aglog migrate 007` first", c.cfg.Account, c.cfg.DB)
		}
		return fmt.Errorf("database %s/%s has an incomplete migration-007 Artifact schema — run `aglog migrate 007` first", c.cfg.Account, c.cfg.DB)
	}
	// Defensive: migration007OpsFor returning an empty plan while
	// schemaHas007 is false should be unreachable, but never let it
	// fall through to the canonical PUT + seed.
	return fmt.Errorf("database %s/%s is not at the canonical 007 schema — run `aglog migrate 007` first", c.cfg.Account, c.cfg.DB)
}
