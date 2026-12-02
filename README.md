# aglog

An agent activity knowledge graph on TerminusDB: a Go CLI (`aglog`), a JSON
Desktop API (`aglog serve`), and a typed MCP stdio server (`aglog mcp`) that
record agent work — sessions, milestones, durable lessons, and the edges
between them — with provenance: model identity, delegation topology,
structured outcomes, and commit pins.

The repository also owns the **wire contract** every client implements
against: [`spec/desktop-app.md`](spec/desktop-app.md) plus the byte-exact
conformance fixtures in [`spec/fixtures/v1/`](spec/fixtures/v1/) (regenerated
deterministically; the drift guard keeps them honest).

## Repository map

| Repository | Contents | License |
|---|---|---|
| **aglog** (this repo) | Go CLI + `serve` + `mcp`, schema, spec + fixtures, reference review queries | **AGPL-3.0** |
| [`aglog-skills`](https://github.com/queernix/aglog-skills) | The `agent-activity-graph` Hermes skill (source of truth) — installable via `hermes skills install queernix/aglog-skills/agent-activity-graph` | GPL-3.0 |
| [`aglog-apple`](https://github.com/queernix/aglog-apple) | SwiftUI client (macOS now; universal macOS/iPadOS/iOS by design) — vendors this repo's spec + fixtures at a pinned tag | GPL-3.0 |
| *future:* `hermes-plugin-aglog` | Desktop-pane plugin (repo root = plugin, per Hermes plugin grammar) | TBD |

## Install

Binaries land on the GitHub releases page once published. From source:

```bash
go install github.com/queernix/aglog@latest
```

### Hermes integration

```bash
# the skill (logging discipline for agents)
hermes skills install queernix/aglog-skills/agent-activity-graph
# the typed tools (query/log/know/session over MCP stdio)
hermes mcp add aglog --command "$(command -v aglog)" --args mcp
```

### Upgrading

- Run `make install` after pulling — stale installed binaries reject new flags.
- End active sessions before upgrading, or restart the session right after — a
  pre-actor state file (legacy `agent` field) is only bridged with a warning.
- **Never** run an *old* binary's `aglog init` against a migrated database: it
  silently re-adds the retired `Agent` class and corrupts the schema/data
  agreement — the version-skew guard only catches the forward direction.

## Operations

Runbooks live in [`docs/operations.md`](docs/operations.md) — podman machine
and durable-storage setup, cold snapshots + restore, the dev-clone drill,
backup-recovery gotchas, server-wedge recovery, and the migration/upgrade
discipline. The essentials:

- **Snapshots are cold** (container stopped, `cp -a` of the bind-mounted
  storage dir), taken before any live migration or compaction; baselines are
  pinned under `aglog-data/snapshots/`.
- **A suite that starts green then fails en masse with deadline-exceeded is
  the server wedged**, not a regression — restart the container, sweep the
  leaked DBs (`?force=true`), re-run.
- **Upgrade rules** (see *Upgrading* above): `make install` after pulling;
  end active sessions first; never run an old binary's `init` against a
  migrated DB.

The weekly review cron is live: Mondays 09:00 `America/New_York`, job
`cba6371ba010` — `aglog review` plus clearly-correct `aglog link` curation
under the `agent-activity-graph` skill; speculative links are deliberately
left.

### Data & disk

Every TerminusDB commit writes an immutable delta layer, and rollup layers
are kept for history — disk grows with commit count, not just data (one
heavy dogfooding day took the live DB from 454 MB to 673 MB). The growth
control is write batching — one commit per logical event, logical commit
messages only — and the chunk store does not garbage-collect deleted
databases, so reclaiming accumulated history needs the periodic
**fresh-store cycle** (snapshot → wipe → rebuild by clone; executed
2026-12-02: 1.0 GB → 7.5 MB). See
[docs/commit-cadence.md](docs/commit-cadence.md) for the full model and
[docs/operations.md](docs/operations.md) for the runbooks.

## Attribution

Commits are authored as `Jamie Schnaitter <68453687+queernix@users.noreply.github.com>`;
agent-executed work carries a `Co-authored-by: Hermes Agent` trailer. The
activity graph itself records agent/model provenance per session and milestone.
The very first commits of this repository (before the project's identity was
settled) carry a placeholder identity; history is never rewritten here —
`--commit` pins in the graph reference these hashes.
