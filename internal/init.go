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
