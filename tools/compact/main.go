// Command compact is the Task 18i history-compaction REPLAY tool — a
// ONE-OFF program, deliberately NOT a public aglog verb (promote only if
// compaction recurs). It reconstructs a source database's commit history
// in the shape Task 18h produces going forward — ONE commit per logical
// event — by replaying every event into a FRESH target database, then
// verifies the result: the instance dumps must be byte-equal.
//
// Usage:
//
//	go run ./tools/compact -source agentlog -target agentlog-replay
//	go run ./tools/compact -source agentlog -target agentlog-replay -report
//
// Connection env as everywhere in aglog: AGLOG_URL AGLOG_USER AGLOG_KEY
// AGLOG_ACCOUNT (source and target are DB NAMES under that account).
//
// Honest losses (Task 18i disclosure): replayed commits carry replay-day
// commit-layer timestamps — all DATA timestamps survive; per-document
// /api/history depth becomes 1; the ensure-family commit messages are
// gone, by intent.
//
// The live swap (drop old DB → rename/import target) is executed
// separately and is user-gated; this tool only replays and verifies.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/queernix/aglog/internal"
)

func main() {
	srcDB := flag.String("source", "", "source database (read-only)")
	tgtDB := flag.String("target", "", "target database (must NOT exist)")
	report := flag.Bool("report", false, "print the replay plan without writing")
	flag.Parse()
	if *srcDB == "" || *tgtDB == "" || *srcDB == *tgtDB {
		fmt.Fprintln(os.Stderr, "usage: compact -source <db> -target <fresh-db> [-report]")
		os.Exit(2)
	}

	cfg := internal.LoadConfig()
	srcCfg, tgtCfg := cfg, cfg
	srcCfg.DB, tgtCfg.DB = *srcDB, *tgtDB
	src := internal.NewClient(srcCfg)
	tgt := internal.NewClient(tgtCfg)
	if !src.Ping() {
		fmt.Fprintf(os.Stderr, "compact: TerminusDB not reachable at %s\n", cfg.URL)
		os.Exit(1)
	}

	plan, err := internal.PlanReplay(src)
	if err != nil {
		fmt.Fprintln(os.Stderr, "compact: "+err.Error())
		os.Exit(1)
	}
	plan.WriteReport(os.Stdout)
	if *report {
		return
	}
	// Refuse a non-fresh target BEFORE writing anything: the replay is
	// idempotent-unsafe by construction (this also makes it physically
	// unable to touch an existing database — the live DB can only ever be
	// the -source).
	if ok, err := tgt.DBExists(); err != nil {
		fmt.Fprintln(os.Stderr, "compact: "+err.Error())
		os.Exit(1)
	} else if ok {
		fmt.Fprintf(os.Stderr, "compact: target %s/%s already exists — replay requires a fresh target\n",
			cfg.Account, *tgtDB)
		os.Exit(1)
	}

	stats, err := internal.Replay(src, tgt, plan, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "compact: "+err.Error())
		os.Exit(1)
	}
	fmt.Printf("done: init commits %d, event commits %d, deferred links %d\n",
		stats.InitCommits, stats.EventCommits, stats.DeferredLinks)
	if len(stats.Verification) > 0 {
		fmt.Fprintf(os.Stderr, "compact: VERIFICATION FAILED — %d instance-dump differences:\n",
			len(stats.Verification))
		for _, d := range stats.Verification {
			fmt.Fprintln(os.Stderr, d)
		}
		os.Exit(1)
	}
	fmt.Println("verification: instance dumps equal (source == target, byte-for-byte)")
}
