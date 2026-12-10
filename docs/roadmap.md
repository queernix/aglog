# aglog backend roadmap

> Extracted 2026-12-09 from the master plan (`.hermes/plans/2026-11-30_104919-agent-activity-graph.md`) and the project worklog; refreshed the same evening after the migration-008 PR merged, per an independent review. History stays in the worklog; this file tracks forward work only.
> **State as-of 2026-12-09 ~22:00 EST:** upstream `upenn/aglog` main carries the rebase-merged 7-commit migration-008 chain (spec → foundation → graph → runtime writes → re-mint → MCP parity → fixtures/acceptance, M008-AC-1..7, every track independently review-gated PASSED). Local and fork main are upstream plus one docs commit. The live dogfood DB has migrations 001–007 applied; 008 is pending. Historical SHAs from before the 2026-12-09 commit-trailer sweep are stale — resolve via the maps in `aglog-artifacts/` (upstream + apple sweep maps, 008 branch replay map).

Scope: the Go CLI (`aglog`), `aglog serve` Desktop API, `aglog mcp` stdio server, schema + migrations, spec + fixtures, and TerminusDB operations.

Status markers: **[in flight]** being implemented · **[next]** ready when prerequisites land · **[queued]** scoped, unscheduled · **[future]** user-directed, deliberately unscheduled · **[standing]** process rule, not a task.

## Now — live migration 008 apply [next, user-gated]

Code-side 008 is fully landed and merged. The remaining work is the live rollout per `docs/operations.md` §6.4, every step gated on explicit user go:

daemon rebuild + install from merged main first (the installed binary predates the merge; the dry-run and rehearsal need the 008 binary) → cold snapshot → `aglog migrate 008 --dry-run` → clone rehearsal → explicit user approval → live apply → post-snapshot as the new baseline → wire verification. Separately — not gated on the live apply — aglog-apple re-vendors the contract (tracked in the apple roadmap).

## Next

- **Spec §6/§7 client-contamination split** — unblocked by the 008 merge: `spec/desktop-app.md` §6/§6.1–§6.5 (including the M1–M4 client milestones and the macOS code standards) and §7 (future platform conformance) describe client behavior, not backend contract; extract them to the client side so the backend spec is contract-only.
- Small fixes: `spec/desktop-app.md:264` "sorts after" wording nit (backwards in a newest-first list; the §3.2 write-surfaces table rows sit at :168–170); `actor.go` error strings advertise a `--kind note` the `log` verb rejects; `spec/desktop-app.md:14` and the §9 references at `:573` cite "the aglog implementation plan" — a workspace file invisible outside the repo; point at repo docs.

## Queued

- TerminusDB 12.1 GA watch — currently pinned `v12.1.0-rc5` (includes the handoff-poller fix `6ab1bf4b65`); rehearse any image bump per `docs/operations.md` §6.4.
- Release cut — tag, GitHub release binaries (README Install is "COMING SOON"), `hermes skills publish` for aglog-skills, MCP registration docs.
- Cron-registration-docs extraction into aglog-skills (queued content task from the conflation cleanup; distinct from the MCP registration docs in the release cut).
- Supersession banners for the stale workspace plan docs once the roadmaps land: the master plan and the frozen desktop-spec plan doc it still cites as normative.
- LaunchAgent pair — `aglog serve` KeepAlive + podman-machine at login; reboots currently self-heal nothing (serve is session-scoped).
- Soak-period cleanup once the user retires the trailer-sweep backups: upstream `backup/pre-trailer-sweep`, fork `rewrite/trailer-sweep`, local tag `pre-trailer-sweep-20261209` (backend), local branches `backup/008-pre-replay` (backend) and `backup/main-pre-sweep` (aglog-apple), `refs/original` filter-branch leftovers (backend's `feat/migration-008-spec-v3`, apple's `main`), the kept-until-soak 008 worktree + branch pair, and the stray pre-sweep worktrees (the agent-scratch fix-forward, ts, perf, review-007, and testenv clones, plus the /private/tmp/aglog-feat checkout).

## Future (user-directed, unscheduled)

- **Granular permissions model** for shared graph access. Default modality (verbatim): "actors have access to nodes they are already associated with." TerminusDB provides only coarse database/branch capabilities — node-level scoping is an aglog-side layer; design exploration before any spec.
- **Parent-child project relationships** — `parent_of`/`child_of` on Project (structural containment, distinct from co_mention). Write path: CLI flag at project creation + a link command. Client-side edge styling is tracked in the aglog-apple roadmap.
- **`hermes-plugin-aglog`** desktop-pane plugin — separate repo per the README repo map.

## Standing rules (process, not tasks)

- **MCP parity in the same PR** as every backend API change (tools, `additionalProperties:false` schemas, descriptions, `main.go` usage, MCP tests, skill tool list).
- **Independent review gate** at commit/merge boundaries; parent verifies with fresh runs, reviewers run the suites themselves.
- **Never test against the dogfood DB** — all suites via `tools/testenv run` against the isolated instance (default `:6364`, named instances per PR #5).
- Cold snapshots before any live migration; write batching + commit-cadence discipline per `docs/commit-cadence.md`.
- Attribution per `AGENTS.md`: human Author, agent `Co-authored-by` trailer on every AI-authored commit.
