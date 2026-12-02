package internal

import (
	"errors"
)

// Task 18j — concurrent-replace safety. The three read-then-replace paths
// (EnsureRepository's drift merge, the artifact commit pin, the artifact
// repository attach) used to GET the document, rebuild it, and PUT it back
// wholesale — last-writer-wins, silently losing every concurrent writer's
// field updates. This file replaces that PUT with per-field conditional
// WOQL replaces: one /api/woql transaction per field being set, the 18d
// Or(delete-then-add, add-when-absent) pattern with the read value pinned
// as a CONSTANT (optimistic concurrency):
//
//	Or( And(Triple(field == read-value), DeleteTriple(read-value), AddTriple(new)),
//	    And(Not(field exists), AddTriple(new)) )
//
// Semantics: field absent at read → guarded add (idempotent); present with
// the value we read → swap; present with a DIFFERENT value (a concurrent
// writer won) → both branches fail → zero solutions → the transaction
// commits NOTHING and surfaces ErrConcurrentUpdate → the driver re-reads,
// re-plans and retries, bounded. No document-PUT fallback exists: probed
// live on 12.1.0-rc3, WOQL expresses every field these paths set —
// xsd:string literals (remote/path/commit) via DataValue constants, the
// repository edge via the 18d Value/node forms.

// ErrConcurrentUpdate marks a lost optimistic-concurrency race: the field a
// conditional replace tried to set changed between the read and the
// transaction. Callers and tests match it with errors.Is; the bounded retry
// driver re-reads and re-plans on it, and a field still contested after
// maxConflictAttempts is a hard error wrapping this sentinel.
var ErrConcurrentUpdate = errors.New("concurrent update")

// maxConflictAttempts bounds the optimistic retry loop: a field still
// contested after this many attempts is a hard error (a live disagreement
// between writers, not a transient race).
const maxConflictAttempts = 3

// fieldUpdate is one per-field conditional replace: swap old→new when the
// stored value still equals old (the value at read time; "" = the field was
// absent), or add new when the field was absent. node selects the object
// value shapes: document ids (Value/node — the probed 18d edge forms) vs
// xsd:string literals (DataValue with an explicit type — probed live).
type fieldUpdate struct {
	pred string
	old  string
	new  string
	node bool
}

// valueConst builds the object-position constant for one of the update's
// values (old in a Triple filter / DeleteTriple, new in an AddTriple).
func (u fieldUpdate) valueConst(s string) map[string]any {
	if u.node {
		return woqlValueNode(s)
	}
	return woqlLiteral(s)
}

// woqlFieldReplace builds the conditional update transaction. A field that
// was ABSENT at read time emits only the guarded add (there is no old value
// to match; the Not(existing) guard makes the add conflict if the field
// appeared meanwhile). Probed live on 12.1.0-rc3: a firing branch reports
// inserts ≥ 1; when the stored value matches neither the old constant nor
// absence, the query has zero solutions, the transaction writes nothing,
// and the response is still HTTP 200 with inserts 0 — that zero is the
// conflict signal the driver reads.
func woqlFieldReplace(id string, u fieldUpdate) map[string]any {
	subject, pred := woqlNodeConst(id), woqlNodeConst(u.pred)
	addNew := woqlAddTriple(id, u.pred, u.valueConst(u.new))
	guardedAdd := woqlAnd(
		woqlNot(woqlTriple(subject, pred, woqlValueVar("Any"))),
		addNew)
	if u.old == "" {
		return guardedAdd
	}
	return woqlOr(
		woqlAnd(
			woqlTriple(subject, pred, u.valueConst(u.old)),
			woqlDeleteTriple(id, u.pred, u.valueConst(u.old)),
			addNew),
		guardedAdd)
}

// applyFieldUpdate lands ONE per-field conditional replace as a single
// /api/woql transaction. Zero inserts — the field holds a value other than
// the one we read — surfaces as ErrConcurrentUpdate; the transaction wrote
// nothing (all-or-nothing), so the caller is free to re-read, re-plan and
// retry.
func applyFieldUpdate(c *Client, id string, u fieldUpdate, author, message string) error {
	inserts, err := c.WoqlUpdateCounted(woqlFieldReplace(id, u), author, message)
	if err != nil {
		return err
	}
	if inserts == 0 {
		return sentinelErrorf(ErrConcurrentUpdate,
			"%s: %s changed concurrently (no longer the read value %q)", id, u.pred, u.old)
	}
	return nil
}

// applyConditional drives the plan→apply loop for one document. initial is
// the caller's read — production passes the fresh GET, so the first attempt
// plans straight away; on conflict the document is re-read and re-planned
// (the plan now sees the concurrent writer's value and decides again —
// "already ours" plans come up empty and land nothing, differing values
// plan a swap against the fresh value). One /api/woql transaction per field
// update, in plan order; a conflict aborts the pass — fields already landed
// are idempotent under the re-plan. missing is returned when a re-read
// finds the document gone (callers pin their own message). The return is
// the number of conflicts observed (0 on a clean landing).
func applyConditional(c *Client, id, author, message string, initial map[string]any, missing error, plan func(doc map[string]any) []fieldUpdate) (int, error) {
	doc := initial
	conflicts := 0
	for attempt := 1; ; attempt++ {
		if doc == nil {
			d, found, err := c.GetOne(id)
			if err != nil {
				return conflicts, err
			}
			if !found {
				return conflicts, missing
			}
			doc = d
		}
		updates := plan(doc)
		if len(updates) == 0 {
			return conflicts, nil
		}
		contested := false
		for _, u := range updates {
			err := applyFieldUpdate(c, id, u, author, message)
			if err == nil {
				continue
			}
			if !errors.Is(err, ErrConcurrentUpdate) {
				return conflicts, err
			}
			conflicts++
			contested = true
			break
		}
		if !contested {
			return conflicts, nil
		}
		if attempt >= maxConflictAttempts {
			return conflicts, sentinelErrorf(ErrConcurrentUpdate,
				"%s: still contested after %d attempts (%d conflicts)", id, maxConflictAttempts, conflicts)
		}
		doc = nil // re-read before the next attempt
	}
}
