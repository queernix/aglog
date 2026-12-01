---
name: agent-activity-graph
description: "Use when doing work: log and query the agent activity graph."
version: 1.1.0
author: Hermes Agent
license: MIT
metadata:
  hermes:
    tags: [knowledge-graph, audit, terminusdb, aglog]
---

# Agent Activity Graph

Use when starting or wrapping a work session, hitting a milestone, learning a
durable fact, or needing prior project knowledge.

A persistent TerminusDB knowledge graph of agent work. Every session, milestone,
and durable lesson is logged with provenance; concepts link work across projects
and time. The `aglog` binary is the only writer — via the CLI or its MCP server
(`aglog mcp`); never hand-rolled REST.

## When to Use

- **Session start** — first command of a task: `aglog session start --agent hermes --project <name>`
- **Milestones** — after each meaningful unit of work: 2–5 `aglog log` calls per
  task, not one per tool call. Log when you would narrate a checkpoint.
  **Commits are milestones** — log them explicitly with the commit id and
  repository (see Commits below).
- **Lessons** — anything you'd want to know next month: `aglog know "..."`
- **Before unfamiliar work** — pull prior knowledge: `aglog context "topic"`

## MCP tools (prefer them in MCP-capable harnesses)

Hermes exposes the same domain core as typed MCP tools (server: `aglog mcp`) —
when present, prefer them: schema-validated inputs, no shell quoting, structured
results. Same binary, same session state file (`.aglog-session.json` in the cwd).

- `aglog_query` {query, count?} → structured hits (id, kind, statement/summary, at, about)
- `aglog_log` {kind, summary, detail?, mentions?, artifacts?, outcome?, commit?, repo?} — CLI flag rules apply verbatim (`commit` XOR `artifacts`; `repo` needs artifacts-or-commit)
- `aglog_know` {statement, about?, detail?}
- `aglog_session` {action: start|end, project, agent, summary?, model?, provider?, parent_session?, repo?, repo_remote?, repo_path?}

The CLI shapes below remain the universal path (scripts, cron, non-MCP
environments) and the reference semantics; the tools mirror them exactly.

## Commands (copy-paste shapes)

```bash
aglog session start --agent hermes --project "Xdmod Containerization" \
  --summary "deploy manifests" --model <model-name> --provider <provider-name>
aglog log --kind investigate --summary "read the ingress controller docs" \
  --mentions "openshift-ingress, cert-manager" --artifacts manifests/route.yaml --outcome ok
aglog know "ROUTES edge-termination must match service TLS policy" \
  --about "openshift-ingress, route-termination"
aglog context "route termination" --count 5
aglog link Activity/<id> related_to Activity/<earlier-id>   # only when a real relationship exists
aglog session end
```

## Vocabulary (keep it consistent — the graph's value depends on it)

- **kinds:** `investigate` `implement` `verify` `fix` `decide` `document`
- **concepts:** lowercase-hyphen labels (`cert-manager`, `sacct`, `slurm-efficiency`).
  The CLI normalizes case/spacing, but write them canonical anyway.
- **artifacts:** real file paths (`--artifacts path1,path2`); same path across
  projects joins into one node — cross-project mapping falls out for free.
- **summaries:** be specific about tools, commands, and files whenever the
  reference could be ambiguous out of context — "TerminusDB `/api/woql`",
  not "the database"; "`oc get routes -n openshift-ingress`", not "a kubectl
  command". Future `context` queries match the vocabulary you log: vague
  summaries are unfindable.

## Edge discipline

Mention concepts on every log (`--mentions`). Link activities with `--related-to`
only when the relationship is real (this fix follows that failure). Do NOT force
links — the weekly review catches orphans; `aglog review` is the check, `aglog link`
the fix.

`aglog link` never auto-creates the object node — linking a review finding to a
not-yet-existing concept fails with "object not found". Create the concept first
(`aglog log --mentions <label>` or `aglog know ... --about <label>`), then re-run
the link.

## Commits

Every meaningful commit gets an explicit log entry carrying the commit id and
the repository, so the graph cross-references git history:

```bash
aglog log --kind implement \
  --summary "atomic link mutations via WOQL transactions (aglog@64a61b1)" \
  --mentions "terminusdb, woql, concurrency" \
  --commit 64a61b1 --repo aglog
```

- `--commit <hash> --repo <slug>` pins the exact repo state: it creates the
  commit artifact (path = hash, commit field = hash, repository edge) in one
  call. The summary still carries the short hash for readability.
- **Outcomes:** every verify/fix/implement milestone carries
  `--outcome ok|failed|blocked` — success rates and failure chains are the
  quantitative record; prose in the summary is unqueryable.
- **Delegation topology:** a child agent's session starts with
  `--parent-session <parent-session-id>` — the parent passes its session id
  in the delegation brief, making fan-out and verification chains traversable.
- One canonical slug per repository, used consistently (`aglog` — not
  sometimes a path, sometimes a URL). Don't batch multiple commits into one
  entry unless they're one logical change.
- **Never amend or rewrite a commit that has been `--commit`-pinned** — the
  graph holds the hash, and rewriting orphans the pin (the reference outlives
  the commit). Fixes to pinned commits land as NEW commits.

## Session mechanics

`.aglog-session.json` in the cwd binds the workspace to the session; `aglog log`
picks it up automatically. If a command says "no active session", run
`aglog session start` first. After `aglog log`, the activity id is remembered —
`aglog know` attributes lessons to it automatically.

After pulling new commits to the repo, rebuild and reinstall the CLI
(`make install`) before interactive use — an installed binary that lags the
repo silently rejects new flags and whitelists with usage or
`predicate_not_allowed` errors that look like bugs in the current code.
