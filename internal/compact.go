package internal

// History-compaction replay (plan Task 18i). TerminusDB commits are
// immutable delta layers and the engine has NO selective squash, so the
// pre-batching write fan-out (one commit per Ensure* document — 53% of
// the live DB's log) cannot be edited away in place. The replay
// reconstructs the EXISTING history in the shape Task 18h produces going
// forward — ONE commit per logical event — into a FRESH target database;
// the old database is then dropped deliberately (the disk reclamation).
//
// The grouping key is the DATA MODEL, not commit-message archaeology:
// each event document carries its own references, so the replay walks
// the graph, not the log.
//
// Guarantees:
//   - document ids are PRESERVED EXACTLY (the replay re-creates the same
//     documents; it never re-mints server-side ids)
//   - all data fields copy VERBATIM (at, started_at, ended_at, summaries,
//     outcomes, commit pins, model/provider, actors sets, …)
//   - referential integrity: events replay in UuidV7-id order (= original
//     write order; sessions precede their activities naturally), each
//     event's commit carries the referenced documents the target still
//     lacks; an event-to-event edge pointing FORWARD (gained post-hoc via
//     `aglog link`) is deferred to a link commit after the event phase
//   - commit messages/authors are the LOGICAL shape the current writer
//     emits ("<kind>: <summary>", "know: <statement>", "session start:
//     <project>", "session end", "link <s> <p> <o>"), author = the
//     event's session actor (data-derived)
//
// Honest losses (disclosed in the plan, on purpose): replayed commits
// carry replay-day commit-layer timestamps — all DATA timestamps
// survive; per-document /api/history depth becomes 1; the ensure-family
// commit messages are gone — by intent.
//
// The replay is idempotent-unsafe by construction: the target must be
// fresh (refused otherwise). Never run it against the live database.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// refField names one document-valued property and its cardinality
// (set=true → Set property holding a list of ids; set=false → optional
// single-valued edge).
type refField struct {
	name string
	set  bool
}

// eventRefFields maps each EVENT class to its document-valued properties.
// Sessions, Activities and Knowledge are the logical events; everything
// they reference rides the event's single commit.
var eventRefFields = map[string][]refField{
	"Session": {{"actor", false}, {"project", false}, {"repository", false}, {"parent", false}},
	"Activity": {{"session", false}, {"part_of", false}, {"mentions", true},
		{"produced", true}, {"related_to", true}, {"actors", true},
		// references (migration 007): external-object artifacts the
		// activity is about — the closure rides the same event commit.
		{"references", true}},
	"Knowledge": {{"discovered_in", false}, {"supersedes", false}, {"about", true},
		// references (migration 007): the Knowledge→Artifact edges.
		{"references", true}},
}

// refDocRefFields maps each REFERENCED-document class to the document
// references it carries itself, so a referenced document's own
// dependencies land in the same batch (Project.repositories → Repository,
// Artifact.repository → Repository, Project.co_mention → the co-mentioned
// Project — migration 004's derived edge replays with its endpoints).
var refDocRefFields = map[string][]refField{
	// names (migration 005): the identity history rides the event commit
	// as ordinary referenced documents — the replay's equality gate covers
	// the identity record verbatim.
	"Project": {{"repositories", true}, {"co_mention", true}, {"names", true}},
	"Artifact": {{"repository", false},
		// Object-graph closure (migration 007): references is a Set,
		// part_of the single containment edge — a referenced artifact
		// pulls its own dependencies into the same replay batch.
		{"references", true}, {"part_of", false}},
}

// initDocTypes are the classes the init phase owns (they never replay as
// events): the migration ledger and the pinned reference queries.
var initDocTypes = map[string]bool{"MigrationRecord": true, "AglogQuery": true}

// emitEmptySet lists the Set properties the current writer ALWAYS emits
// explicitly (even as []): mentions/produced on Activity, about on
// Knowledge. related_to/actors are omitted when empty — matching the
// writer's document shape exactly, so a replayed doc is byte-identical to
// a freshly written one.
var emitEmptySet = map[string]bool{"mentions": true, "produced": true, "about": true}

func isEventDocType(typ string) bool { return eventRefFields[typ] != nil }

// isEventDocID reports whether an id addresses an event document
// (Session/…, Activity/…, Knowledge/… — the id prefix carries the class).
func isEventDocID(id string) bool {
	prefix, _, _ := strings.Cut(id, "/")
	return isEventDocType(prefix)
}

// uuidKey extracts the UuidV7 tail of a document id ("Session/<uuid>" →
// "<uuid>") — the time-ordered sort key. UuidV7 ids are minted in write
// order, so lexical order on the tail IS the original event order.
func uuidKey(id string) string {
	if _, tail, ok := strings.Cut(id, "/"); ok {
		return tail
	}
	return id
}

// fieldIDs returns the document ids held by one refField of doc.
func fieldIDs(doc map[string]any, f refField) []string {
	if f.set {
		return idList(doc, f.name)
	}
	if id := str(doc, f.name); id != "" {
		return []string{id}
	}
	return nil
}

// DeferredLink is one event-to-event edge that points FORWARD in the
// replay order — the source gained it post-hoc (`aglog link` can add an
// edge in either direction). The event's payload omits it and it lands as
// a link commit after the event phase, with the current writer's link
// message shape, so the final graph is identical.
type DeferredLink struct {
	Subject string
	Pred    string
	Object  string
	Author  string
	Set     bool
}

// ReplayEvent is one logical event of the source, in replay order.
type ReplayEvent struct {
	Doc        map[string]any // the verbatim source document
	ID         string
	Type       string
	Author     string // data-derived: the event's session actor name
	Message    string // the logical message the current writer emits
	SessionEnd bool   // Session carrying ended_at → a follow-up "session end" commit
}

// ReplayPlan is the computed replay: the ordered events, the deferred
// forward-reference links, per-type source document counts, and any
// source documents no event reaches (the honest-losses warning list —
// the replay never invents an event for them, it reports them).
type ReplayPlan struct {
	Events    []ReplayEvent
	Deferred  []DeferredLink
	DocCounts map[string]int
	Unhandled []string
}

// ProjectedEventCommits is the commit count the event phase will land:
// one per event, one extra per session-end Replace, one per deferred
// link (init commits are additional).
func (p *ReplayPlan) ProjectedEventCommits() int {
	n := len(p.Events)
	for _, e := range p.Events {
		if e.SessionEnd {
			n++
		}
	}
	return n + len(p.Deferred)
}

// WriteReport prints the plan without writing anything (the tool's
// --report mode): source document counts, logical event count, the
// projected commit count, ordering bounds, deferred links, and the
// unhandled-document warning.
func (p *ReplayPlan) WriteReport(w io.Writer) {
	total := 0
	for _, n := range p.DocCounts {
		total += n
	}
	fmt.Fprintf(w, "replay plan: %d source documents\n", total)
	for _, typ := range slices.Sorted(maps.Keys(p.DocCounts)) {
		fmt.Fprintf(w, "  %-16s %d\n", typ, p.DocCounts[typ])
	}
	fmt.Fprintf(w, "logical events: %d, projected event commits: %d (+ init commits)\n",
		len(p.Events), p.ProjectedEventCommits())
	if len(p.Events) > 0 {
		fmt.Fprintf(w, "order: first %s … last %s (UuidV7 id order = original write order)\n",
			p.Events[0].ID, p.Events[len(p.Events)-1].ID)
	}
	if len(p.Deferred) > 0 {
		fmt.Fprintf(w, "deferred forward-reference links: %d\n", len(p.Deferred))
		for _, dl := range p.Deferred {
			fmt.Fprintf(w, "  %s --%s--> %s\n", dl.Subject, dl.Pred, dl.Object)
		}
	}
	if len(p.Unhandled) > 0 {
		fmt.Fprintf(w, "WARNING: %d source documents no event reaches (NOT replayed):\n", len(p.Unhandled))
		for _, id := range p.Unhandled {
			fmt.Fprintf(w, "  %s\n", id)
		}
	}
}

// replayCtx caches the source lookups the plan derivation needs (session
// docs and actor names are resolved repeatedly across events).
type replayCtx struct {
	src      *Client
	sessions map[string]map[string]any // session id → doc
	actors   map[string]string         // actor id → name
}

func (r *replayCtx) session(id string) (map[string]any, error) {
	if id == "" {
		return nil, nil
	}
	if d, ok := r.sessions[id]; ok {
		return d, nil
	}
	d, found, err := r.src.GetOne(id)
	if err != nil {
		return nil, err
	}
	if !found || typeOf(d) != "Session" {
		return nil, fmt.Errorf("replay: session %s not found in source", id)
	}
	r.sessions[id] = d
	return d, nil
}

func (r *replayCtx) actorName(id string) (string, error) {
	if id == "" {
		return "aglog", nil
	}
	if n, ok := r.actors[id]; ok {
		return n, nil
	}
	d, found, err := r.src.GetOne(id)
	if err != nil {
		return "", err
	}
	if !found {
		return "aglog", nil // the writer default stands in
	}
	name := str(d, "name")
	if name == "" {
		name = "aglog"
	}
	r.actors[id] = name
	return name, nil
}

// authorFor derives the event's commit author from the DATA: the name of
// the actor of the session the event belongs to (the current writer
// commits as the CLI session's actor; the replay has no session state,
// so it walks the graph: activity → session → actor, knowledge →
// discovered_in → activity → session → actor).
func (r *replayCtx) authorFor(doc map[string]any) (string, error) {
	var sessionID string
	switch typeOf(doc) {
	case "Session":
		sessionID = idOf(doc)
	case "Activity":
		sessionID = str(doc, "session")
	case "Knowledge":
		actID := str(doc, "discovered_in")
		if actID == "" {
			return "aglog", nil
		}
		act, found, err := r.src.GetOne(actID)
		if err != nil {
			return "", err
		}
		if !found {
			return "aglog", nil // dangling discovered_in: writer default
		}
		sessionID = str(act, "session")
	}
	sdoc, err := r.session(sessionID)
	if err != nil {
		return "", err
	}
	if sdoc == nil {
		return "aglog", nil
	}
	return r.actorName(str(sdoc, "actor"))
}

// messageFor derives the LOGICAL message — exactly what the current
// writer emits for the event, so the target's log shape equals the
// go-forward shape.
func (r *replayCtx) messageFor(doc map[string]any) (string, error) {
	switch typeOf(doc) {
	case "Activity":
		return str(doc, "kind") + ": " + str(doc, "summary"), nil
	case "Knowledge":
		return "know: " + truncate(str(doc, "statement"), 80), nil
	case "Session":
		name := ""
		if pid := str(doc, "project"); pid != "" {
			pdoc, found, err := r.src.GetOne(pid)
			if err != nil {
				return "", err
			}
			if found {
				name = str(pdoc, "name")
			}
		}
		if name == "" {
			name = str(doc, "summary") // projectless session: the summary stands in
		}
		return "session start: " + name, nil
	}
	return "", fmt.Errorf("replay: unknown event type %q", typeOf(doc))
}

// PlanReplay reads the source (read-only — this is the --report mode's
// engine) and computes the replay plan.
func PlanReplay(src *Client) (*ReplayPlan, error) {
	all, err := src.ListAllDocs()
	if err != nil {
		return nil, err
	}
	plan := &ReplayPlan{DocCounts: map[string]int{}}
	var events []map[string]any
	reachable := map[string]bool{}
	for _, d := range all {
		plan.DocCounts[typeOf(d)]++
		if isEventDocType(typeOf(d)) {
			events = append(events, d)
			reachable[idOf(d)] = true
		}
	}
	// UuidV7-id order = original write order (sessions precede their
	// activities naturally; part_of/supersedes point backward).
	slices.SortStableFunc(events, func(a, b map[string]any) int {
		return strings.Compare(uuidKey(idOf(a)), uuidKey(idOf(b)))
	})
	order := make(map[string]int, len(events))
	for i, d := range events {
		order[idOf(d)] = i
	}

	ctx := &replayCtx{src: src, sessions: map[string]map[string]any{}, actors: map[string]string{}}
	mark := func(id string) error { return markReachable(src, id, reachable) }
	for i, d := range events {
		author, err := ctx.authorFor(d)
		if err != nil {
			return nil, err
		}
		message, err := ctx.messageFor(d)
		if err != nil {
			return nil, err
		}
		ev := ReplayEvent{
			Doc: d, ID: idOf(d), Type: typeOf(d), Author: author, Message: message,
			SessionEnd: typeOf(d) == "Session" && str(d, "ended_at") != "",
		}
		for _, f := range eventRefFields[ev.Type] {
			for _, ref := range fieldIDs(d, f) {
				if j, ok := order[ref]; ok && j > i {
					// A forward event-to-event edge: id order cannot
					// place the object first — defer it.
					plan.Deferred = append(plan.Deferred, DeferredLink{
						Subject: ev.ID, Pred: f.name, Object: ref, Author: author, Set: f.set})
					continue
				}
				if !isEventDocID(ref) {
					if err := mark(ref); err != nil {
						return nil, err
					}
				}
			}
		}
		plan.Events = append(plan.Events, ev)
	}
	// Unhandled: source documents no event reaches and no init phase
	// owns. They would be LOST by the replay — report them honestly.
	for _, d := range all {
		id := idOf(d)
		if !reachable[id] && !initDocTypes[typeOf(d)] {
			plan.Unhandled = append(plan.Unhandled, id)
		}
	}
	return plan, nil
}

// markReachable records one referenced document (and, recursively, the
// documents it references) as replay-reachable.
func markReachable(src *Client, id string, reachable map[string]bool) error {
	if id == "" || reachable[id] {
		return nil
	}
	reachable[id] = true
	doc, found, err := src.GetOne(id)
	if err != nil {
		return err
	}
	if !found {
		return nil // dangling: ensureRefDoc reports it at replay time
	}
	for _, f := range refDocRefFields[typeOf(doc)] {
		for _, rid := range fieldIDs(doc, f) {
			if err := markReachable(src, rid, reachable); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReplayStats reports what one replay landed.
type ReplayStats struct {
	InitCommits   int      // commits on the target after the init phase (measured via /api/log)
	EventCommits  int      // logical event commits (incl. session-end Replaces)
	DeferredLinks int      // forward-reference link commits
	Verification  []string // instance-dump diffs source vs target (empty = equal)
}

// Replay reconstructs src's instance graph into tgt with ONE commit per
// logical event. tgt must NOT exist — the replay is idempotent-unsafe by
// construction; a non-fresh target is refused, never merged into. plan
// may be nil (derived from src); out receives per-event progress (nil =
// discard). The replay NEVER writes to src.
func Replay(src, tgt *Client, plan *ReplayPlan, out io.Writer) (*ReplayStats, error) {
	if out == nil {
		out = io.Discard
	}
	if ok, err := tgt.DBExists(); err != nil {
		return nil, err
	} else if ok {
		return nil, fmt.Errorf("target database %s/%s already exists — replay requires a fresh target",
			tgt.cfg.Account, tgt.cfg.DB)
	}
	if plan == nil {
		p, err := PlanReplay(src)
		if err != nil {
			return nil, err
		}
		plan = p
	}
	stats := &ReplayStats{}
	if err := initTarget(src, tgt); err != nil {
		return nil, fmt.Errorf("init target: %w", err)
	}
	n, err := commitCount(tgt)
	if err != nil {
		return nil, err
	}
	stats.InitCommits = n

	deferredBySubject := map[string][]DeferredLink{}
	for _, dl := range plan.Deferred {
		deferredBySubject[dl.Subject] = append(deferredBySubject[dl.Subject], dl)
	}
	for i, ev := range plan.Events {
		// ONE batched commit per event (the Task 18h writeBatch writer):
		// every referenced document the target still lacks, then the
		// event's own document last.
		b := newWriteBatch(tgt)
		seen := map[string]bool{}
		for _, f := range eventRefFields[ev.Type] {
			for _, ref := range fieldIDs(ev.Doc, f) {
				if isEventDocID(ref) {
					continue // events are ordered; forward ones are deferred
				}
				if err := ensureRefDoc(b, src, tgt, ref, seen); err != nil {
					return nil, fmt.Errorf("event %s: %w", ev.ID, err)
				}
			}
		}
		primary, err := copyDoc(ev.Doc)
		if err != nil {
			return nil, err
		}
		stripForwardRefs(primary, deferredBySubject[ev.ID])
		if ev.SessionEnd {
			// The end stamp lands on its own Replace — the current
			// writer's two-commit session shape.
			delete(primary, "ended_at")
		}
		if _, err := b.flush(primary, ev.Author, ev.Message); err != nil {
			return nil, fmt.Errorf("event %s: %w", ev.ID, err)
		}
		stats.EventCommits++
		if ev.SessionEnd {
			// The end stamp lands on its own Replace — the current
			// writer's two-commit session shape. The re-send is a
			// FRESH COPY stripped of forward references, exactly like
			// the start flush: re-sending the original doc would dangle
			// a deferred edge against a target that does not hold the
			// object yet (the live-rehearsal bug: an ended session
			// whose parent references a later-id session) — the edge
			// lands as a post-phase link commit instead.
			endDoc, err := copyDoc(ev.Doc)
			if err != nil {
				return nil, err
			}
			stripForwardRefs(endDoc, deferredBySubject[ev.ID])
			if err := tgt.Replace(endDoc, ev.Author, "session end"); err != nil {
				return nil, fmt.Errorf("session end %s: %w", ev.ID, err)
			}
			stats.EventCommits++
		}
		fmt.Fprintf(out, "event %d/%d [%s] %s\n", i+1, len(plan.Events), ev.Author, ev.Message)
	}
	for _, dl := range plan.Deferred {
		query := woqlAddTriple(dl.Subject, dl.Pred, woqlValueNode(dl.Object))
		if !dl.Set {
			query = woqlReplaceLink(dl.Subject, dl.Pred, dl.Object)
		}
		message := fmt.Sprintf("link %s %s %s", dl.Subject, dl.Pred, dl.Object)
		if err := tgt.WoqlUpdate(query, dl.Author, message); err != nil {
			return nil, fmt.Errorf("deferred link: %w", err)
		}
		stats.DeferredLinks++
		fmt.Fprintf(out, "deferred link [%s] %s\n", dl.Author, message)
	}

	diffs, err := DumpDiff(src, tgt)
	if err != nil {
		return nil, err
	}
	stats.Verification = diffs
	if len(diffs) == 0 {
		fmt.Fprintln(out, "verified: instance dumps equal (source == target)")
	} else {
		fmt.Fprintf(out, "VERIFICATION FAILED: %d instance-dump differences\n", len(diffs))
	}
	return stats, nil
}

// ensureRefDoc adds src's VERBATIM copy of one referenced document to the
// batch when the target lacks it — the batch's ensure semantics minus
// the re-minted timestamps: @ids and every data field copy verbatim. The
// document's own references (Project.repositories, Artifact.repository)
// are ensured first, so referential integrity holds inside the array
// POST (referenced documents precede the documents referencing them).
func ensureRefDoc(b *writeBatch, src, tgt *Client, id string, seen map[string]bool) error {
	if id == "" || seen[id] {
		return nil
	}
	seen[id] = true
	if _, found, err := tgt.GetOne(id); err != nil {
		return err
	} else if found {
		return nil
	}
	doc, found, err := src.GetOne(id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("source lacks referenced document %s", id)
	}
	for _, f := range refDocRefFields[typeOf(doc)] {
		for _, rid := range fieldIDs(doc, f) {
			if err := ensureRefDoc(b, src, tgt, rid, seen); err != nil {
				return err
			}
		}
	}
	b.add(doc)
	return nil
}

// stripForwardRefs removes this event's deferred (forward) event-to-event
// references from the payload copy — they land as link commits after the
// event phase. An emptied Set keeps the current writer's document shape:
// mentions/produced/about stay explicit [], related_to/actors are
// omitted.
func stripForwardRefs(doc map[string]any, deferred []DeferredLink) {
	for _, dl := range deferred {
		if !dl.Set {
			delete(doc, dl.Pred)
			continue
		}
		kept := make([]string, 0, len(idList(doc, dl.Pred)))
		for _, id := range idList(doc, dl.Pred) {
			if id != dl.Object {
				kept = append(kept, id)
			}
		}
		if len(kept) == 0 && !emitEmptySet[dl.Pred] {
			delete(doc, dl.Pred)
		} else {
			doc[dl.Pred] = kept
		}
	}
}

// copyDoc deep-copies a raw document (the replay mutates the primary's
// copy; the source document map stays untouched).
func copyDoc(doc map[string]any) (map[string]any, error) {
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := readJSON(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// initTarget builds the target's init phase: schema plus the source's
// AglogQuery pins and MigrationRecords, VERBATIM — they ride the init
// phase, never the event stream. The init docs MIRROR the source exactly
// (applied_at is data; a pin's stored version is the equality ground
// truth) because the binding verification gate allows ZERO divergence
// between the instance dumps. For an at-head source — the only replay
// target this tool is for — the mirrored docs ARE the init ≡ head
// convergence state, byte for byte; upgrading a stale source is
// migrate/review's job, deliberately out of scope here.
func initTarget(src, tgt *Client) error {
	if err := tgt.CreateDB("Agent Activity Graph", "Traceable, queryable log of agent work"); err != nil {
		return err
	}
	if err := tgt.ApplySchema(SchemaDocs()); err != nil {
		return err
	}
	srcDocs, err := src.ListAllDocs()
	if err != nil {
		return err
	}
	for _, d := range srcDocs {
		switch typeOf(d) {
		case "AglogQuery":
			if err := upsertInitDoc(tgt, d, "ensure aglog query "+str(d, "name")); err != nil {
				return err
			}
		case "MigrationRecord":
			if err := upsertInitDoc(tgt, d, "migration record "+str(d, "id")); err != nil {
				return err
			}
		}
	}
	return nil
}

// upsertInitDoc lands one init-phase document VERBATIM: created when
// absent, Replaced when the stored copy differs (EnsureAglogQuery's
// Replace-on-drift convergence, generalized to the init doc set).
func upsertInitDoc(c *Client, doc map[string]any, message string) error {
	stored, found, err := c.GetOne(idOf(doc))
	if err != nil {
		return err
	}
	if found && canonicalDoc(stored) == canonicalDoc(doc) {
		return nil
	}
	if !found {
		_, err := c.Post([]map[string]any{doc}, "aglog", message, false)
		return err
	}
	return c.Replace(doc, "aglog", message)
}

// commitCount reads a database's commit ledger length (GET /api/log).
func commitCount(c *Client) (int, error) {
	data, status, err := c.do("GET", "/api/log/"+c.cfg.Account+"/"+c.cfg.DB, nil, nil)
	if err != nil {
		return 0, err
	}
	if status < 200 || status >= 300 {
		return 0, apiErr("read commit log", status, data)
	}
	var entries []map[string]any
	if err := json.Unmarshal(data, &entries); err != nil {
		return 0, fmt.Errorf("decode commit log: %w; body: %s", err, truncate(string(data), 300))
	}
	return len(entries), nil
}

// DumpDiff compares the FULL instance dumps of two databases (a = source,
// b = target): every document, canonical JSON keyed by @id. Empty result
// = the databases hold the same documents with byte-equivalent content —
// the Task 18i Step-3 equality gate.
func DumpDiff(a, b *Client) ([]string, error) {
	docsA, err := a.ListAllDocs()
	if err != nil {
		return nil, err
	}
	docsB, err := b.ListAllDocs()
	if err != nil {
		return nil, err
	}
	ka := make(map[string]string, len(docsA))
	for _, d := range docsA {
		ka[idOf(d)] = canonicalDumpDoc(d)
	}
	kb := make(map[string]string, len(docsB))
	for _, d := range docsB {
		kb[idOf(d)] = canonicalDumpDoc(d)
	}
	var diffs []string
	for id, want := range ka {
		got, ok := kb[id]
		if !ok {
			diffs = append(diffs, "missing in target: "+id)
			continue
		}
		if got != want {
			diffs = append(diffs, "differs: "+id+"\n  source: "+want+"\n  target: "+got)
		}
	}
	for id := range kb {
		if _, ok := ka[id]; !ok {
			diffs = append(diffs, "extra in target: "+id)
		}
	}
	slices.Sort(diffs)
	return diffs, nil
}

// canonicalDumpDoc renders one document for dump comparison: JSON with
// sorted keys (encoding/json sorts map keys) and sorted arrays — Set
// properties are ORDERLESS on the wire (the store's return order is an
// implementation detail, not data), and the schema has no order-bearing
// list property, so sorting loses nothing.
func canonicalDumpDoc(d map[string]any) string {
	b, err := json.Marshal(sortArrays(d))
	if err != nil {
		return fmt.Sprintf("%v", d)
	}
	return string(b)
}

// sortArrays recursively canonicalizes a decoded JSON value: every array
// is sorted by its elements' canonical rendering.
func sortArrays(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[k] = sortArrays(val)
		}
		return m
	case []any:
		out := make([]any, 0, len(t))
		for _, e := range t {
			out = append(out, sortArrays(e))
		}
		slices.SortFunc(out, func(a, b any) int {
			ja, _ := json.Marshal(a)
			jb, _ := json.Marshal(b)
			return bytes.Compare(ja, jb)
		})
		return out
	default:
		return v
	}
}
