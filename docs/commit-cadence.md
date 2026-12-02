# Commit cadence & history compaction

> **Status: FINAL (2026-12-02).** Tasks 18h (write batching), 18j
> (concurrent-replace safety), and 18i (history compaction by replay) have
> all landed; the live compaction swap and the fresh-store cycle were both
> executed and verified on 2026-12-02. Every claim below is measured against
> the live system; superseded claims are corrected in place with dated notes.

Companion runbook: [`operations.md`](operations.md) (§2 snapshots + restore,
§4 leaked-DB sweep, §6 migration discipline).

## 1. Why cadence matters: disk growth is commit growth (measured)

TerminusDB 12.1 storage model, probed live on 2026-12-01:

- **Every commit creates an immutable delta layer.** The auto-optimize
  rollup plugin (enabled by default, probabilistic after commits, log₃
  strategy) merges layers for reads — but rollup is a READ-performance
  optimization, NOT disk reclamation: rollup layers are stored on disk
  alongside the layers they cover; every layer is kept, because each one
  backs a historic view. There is no background reclamation of history.
- **Deduplication is native** (content-addressed storage — five
  near-identical commits added exactly one new storage unit in a live
  probe). **[CORRECTED 2026-12-02]** An earlier revision claimed deleted
  databases reclaim their storage fully — that probe was MISLED BY DEDUP:
  the throwaway test DB's chunks had deduplicated almost entirely against
  existing ones, so its "reclamation" was one exclusive chunk. Measured on
  the real thing: dropping a 1.0 GB database left the chunk count unchanged
  (4,103 storage units before AND after). **The chunk store does not
  garbage-collect a deleted database's layers.**
- **The levers that actually reclaim disk:** `squash` — collapses commits and
  DISCARDS intermediate history; **forbidden by policy here** (commit pins
  and audit history are the point of this graph, and native squash is
  whole-branch only — no selective squash exists). **[CORRECTED 2026-12-02]**
  An earlier revision named export→import as the honest ~96% reclaim — that
  conflated the export-BUNDLE size (29 MB) with on-disk reclamation: the
  imported database's new layers were written into the SAME chunk store,
  leaving the old mass in place. The reclaim that actually works is the
  **fresh-store cycle** (executed 2026-12-02): hold the state (cold snapshot
  + instance dump), wipe the storage directory, start a fresh server, and
  rebuild by cross-server clone of the compacted database — measured result:
  **1.0 GB → 7.5 MB** (~99%; 4,103 → 301 storage units).
- **Write pattern is the growth multiplier.** Many small commits accumulate
  layers fastest. Measured on the live DB (2026-12-01): **53% of all commits
  were ensure-family noise** — 167 of 316 (62 ensure concept, 37 ensure
  artifact, 33 attach artifact, 31 pin artifact, 3 ensure project, 1 ensure
  repository). A writer that does one POST per document (ensure-style
  get-or-create helpers) multiplies commits ~5–8× per logical event.

Anatomy of the live DB at that measurement: 673 MB total on disk — 667 MB
`db/` (~4.1k content-addressed storage units, i.e. delta layers + rollups)
against 6.6 MB `vectorlink/`. The disk mass is commit layers, not data and
not the vector index; the data itself exports to a 29 MB bundle.

Audit the commit log before assuming data growth (command shape TESTED
2026-12-02):

```bash
curl -su admin:root http://127.0.0.1:6363/api/log/admin/agentlog \
  | grep -o '"message":"[^"]*"' | cut -d'"' -f4 | awk '{print $1}' | sort | uniq -c | sort -rn
```

Logical messages start with the event (`investigate:`, `implement:`, `know:`,
`session`); noise starts with `ensure`, `attach`, `pin`. On the pre-batching
live log the ensure family was the majority (counts above).

## 2. Write batching — one commit per logical event

> **LANDED + PROVEN LIVE (18h, commit `477588c`).** The cadence tests pin the
> exact behavior (one commit per invocation — log was 8, know 4, session
> start 4, all → 1 — the logical message, batch race recovery), and the live
> proof ran in production: a dogfood `aglog log` grew `/api/log` by exactly
> 1 with the logical message and the actor as author.

Semantics per Task 18h:

- **One TerminusDB commit per logical event** — a `log` invocation, a `know`,
  a `session start` each produce exactly one commit. The wire contract is
  UNCHANGED: payload shapes identical; fixtures stay byte-identical. The
  drift guard is the tripwire — if any fixture differs, STOP and investigate
  rather than regenerate: a diff means a payload shape changed, which this
  change must not do.
- **Mechanism.** A write-batch collector above the existing `Ensure*`
  helpers (which remain for paths that genuinely need one): documents are
  collected after the same GET pre-flight, then `Flush` issues ONE array
  POST — referenced docs ordered before referencing docs (the document API
  resolves referential integrity in array order within a single commit) —
  carrying the logical event's message.
- **Batch race recovery.** An array POST is all-or-nothing on id collision
  (rc3: HTTP 400 `api:DocumentIdAlreadyExists`): re-read ALL batch ids, keep
  the winner for any that now exist (idempotent ensure semantics — the
  winner IS the correct document), retry with only the missing ones. This
  generalizes the single-doc create-race recovery to the batch case.
- **Command paths.** `log`: concepts (+ artifacts + repository when
  `--commit`/`--repo`/`--artifacts` given) + the Activity doc → one commit,
  message `<kind>: <summary>`. `know`: concepts + the Knowledge doc → one
  commit. `session start`: actor + project + repository + the Session doc →
  one commit; `session end` stays one Replace. `link` is already one WOQL
  transaction — unchanged. Rare Replace paths (pin/attach on PRE-EXISTING
  artifacts) stay separate commits — residual, documented; the common
  forward path (artifact created WITH commit/repository inline) needs no
  Replaces at all. The MCP tools call the same internal functions and
  inherit batching for free.
- **What the commit log SHOULD look like:** logical messages only — zero
  ensure-family noise. Live spot-check after `make install`: one dogfood
  `aglog log` → `/api/log` grows by exactly one commit, carrying the logical
  message.
- **Pinned by tests.** Commit-cadence tests assert via `/api/log` the commit
  count per invocation — one `aglog log` with 3 NEW mentions + 1 new
  artifact + `--commit` + `--repo` → exactly 1 commit (pre-batching: ~8) —
  plus the single commit's logical message, and the batch race recovery (a
  concurrent create seeded between pre-flight and flush still succeeds with
  correct ids, no duplicate docs).

## 3. History compaction by replay

> **EXECUTED 2026-12-02 (live swap + fresh-store cycle, both verified).**
> This section was written against the approved Task 18i text; it is now
> grounded in the landed implementation and the executed operations.

**When warranted.** Batching slows FUTURE growth; it does not reclaim the
existing layer mass. Compaction reconstructs the history in the
one-commit-per-event shape (executed: **325 commits, 53% ensure-noise →
139 commits, one init-phase message**), and the paired fresh-store cycle
reclaims the on-disk mass (executed: **1.0 GB → 7.5 MB**). User-gated; the
operational trigger is disk growth dominated by history rather than data.
Watch `du -sh aglog-data/terminusdb` and the storage-unit count
(`ls aglog-data/terminusdb/db | wc -l`); a widening gap between on-disk
size and the data's true weight is the compaction signal.
Always batch first (18h) so new growth is already at the intended rate
before paying for a compaction.

**Why replay (not squash).** TerminusDB has no selective squash: native
squash is whole-branch collapse (history lost), and commits are immutable
layers — no DAG editing. Reshaping history into one-commit-per-logical-event
is only possible by rebuilding it: REPLAY.

**Intended commit shape after compaction.** One commit per logical event,
plus the init commit (schema + AglogQuery + MigrationRecords — init ≡
migrate-to-head).

**Replay procedure (high level).**

1. **Capture:** full instance dump of the live DB (GET all docs, all types —
   the verification baseline) + a fresh pre-compact cold snapshot
   (operations.md §2.2 — the post-actor baseline is stale by however much
   the DB has grown).
2. **Replay into a SCRATCH DB, never the live one:** `aglog init`, then for
   each logical event in UuidV7-id order (time-ordered by construction =
   original write order; sessions naturally precede their activities) ONE
   batched array POST via the 18h write-batch writer — missing referenced
   docs (concepts/artifacts/repository/project/actor) + the event doc,
   author = the event's session actor (data-derived), message = the logical
   message (`<kind>: <summary>`). MigrationRecords ride the init commit.
3. **Verify — required gates before any swap:** instance dumps OLD vs NEW
   equal (same doc set, byte-equivalent content; the only legal divergence:
   none — query docs + migration records are emitted identically by init);
   commit count NEW == number of logical events + init; every commit's
   message is a logical message (zero ensure-family); graph payload + review
   output + timeline byte-comparable against the OLD DB's outputs.
4. **Swap (USER-GATED, parent-executed):** export scratch bundle → DROP old
   `agentlog` → create fresh `agentlog` → import bundle → verify counts +
   schema + `migrate list` (001/002 applied via records) → `POST /api/index`
   + context smoke → post-compact snapshot = the new baseline. The
   compaction itself is logged to the graph as an activity with the manifest
   artifact — the graph keeps the true story; the DB's replayed history is
   the compacted view.

**Honest losses (disclosed on purpose).** Replayed commits carry the replay
day's commit-layer timestamps — all DATA timestamps (`at`, `started_at`, …)
survive. Per-document `/api/history` depth becomes 1 (each document's history
= its replay commit). The ensure-family commit messages are gone — by
intent.

**Tooling.** The replay tool is a one-off program in the repo (e.g.
`tools/compact.go`), not a public CLI verb; promote it only if compaction
recurs. It is TDD-tested against fixture-DB replays (same doc set,
event-count commits, id ordering, batch-race safety); the live-run gates are
steps 3–4 above.
