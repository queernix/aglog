package internal

import (
	"flag"
	"fmt"
)

// CmdInit creates the database (when missing) and applies the schema. Idempotent.
func CmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	_ = fs.Parse(args)

	c := NewClient(LoadConfig())
	if !c.Ping() {
		return fmt.Errorf("TerminusDB not reachable at %s (docker compose up -d; env AGLOG_URL/AGLOG_KEY)", c.cfg.URL)
	}
	if err := c.CreateDB("Agent Activity Graph", "Traceable, queryable log of agent work"); err != nil {
		return err
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		return err
	}
	fmt.Printf("ok %s/%s (schema: %d classes)\n", c.cfg.Account, c.cfg.DB, len(SchemaDocs()))
	return nil
}
