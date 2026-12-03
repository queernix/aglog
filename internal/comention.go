package internal

import (
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
)

// Co-mention derivation — the Project↔Project provenance edge. Cross-project
// relatedness previously lived only in shared neighbors (an activity
// reaching a project through its session, a concept it mentions), never as
// a direct edge: `aglog log --mentions "aglog, aglog-apple"` creates
// Activity→Concept edges, and two projects co-mentioned in ONE write were
// structurally unrelated. The co_mention predicate (Set<Project> on Project,
// migration 004) closes that gap: when a single write — an Activity via
// --mentions or a Knowledge via --about — mentions 2+ EXISTING projects (a
// mention label whose slug matches a Project id, the Concept/<slug> ↔
// Project/<slug> join), the pairwise edges are derived at WRITE TIME, in
// the same command as the mention fan-out (the writeBatch flush issues the
// edge commit immediately after the event's commit — the document-array
// POST cannot carry mutations of documents that already exist, so the
// edges land as one WOQL AddTriple transaction per event).
//
// Cardinality follows the existing link model, not a new one: co_mention is
// a Set predicate, the store dedupes Set edges, so the pair edge EXISTS
// ONCE per unordered pair (upsert semantics — re-derivation is a no-op,
// and a duplicate apply inserts nothing). The stored shape is canonical:
// subject = lexicographically smaller id, one edge per pair; a pair
// curation-linked in the other direction is never duplicated.
//
// The write-time derivation fires only when BOTH projects exist at write
// time (a mention of a project-to-be is a mention of a concept). The
// historical and late-project windows are closed by the RE-RUNNABLE data
// backfill, CmdBackfillComentions (`aglog backfill-comentions`).

// coMentionEdge is one canonical undirected pair stored as a directed
// triple: subject is the lexicographically smaller project id, so one
// unordered pair has exactly one stored shape and re-derivation targets
// the same triple the store dedupes.
type coMentionEdge struct{ subject, object string }

// coMentionEdgeString renders one edge for commit messages and CLI output.
func coMentionEdgeString(e coMentionEdge) string {
	return e.subject + " <-> " + e.object
}

// coMentionEdgesFor computes the canonical pairwise edges of ONE write's
// project set: every unordered pair once, sorted (smaller id first) and in
// deterministic order. Fewer than two distinct projects yield no edges —
// co-mention is a relation BETWEEN projects, not a property of one.
func coMentionEdgesFor(projectIDs []string) []coMentionEdge {
	uniq := make([]string, 0, len(projectIDs))
	seen := map[string]bool{}
	for _, id := range projectIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	sort.Strings(uniq)
	var edges []coMentionEdge
	for i := 0; i < len(uniq); i++ {
		for j := i + 1; j < len(uniq); j++ {
			edges = append(edges, coMentionEdge{uniq[i], uniq[j]})
		}
	}
	return edges
}

// pairKey is the unordered identity of two ids (sorted, NUL-joined).
func pairKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + "\x00" + b
}

// missingCoMentionEdges filters edges against the current documents: a pair
// is planned only when absent in BOTH directions — the derivation writes
// the canonical direction, but an edge curation created in the other
// direction already proves the pair and is never duplicated.
func missingCoMentionEdges(docs []Project, edges []coMentionEdge) []coMentionEdge {
	have := map[string]bool{}
	for _, d := range docs {
		for _, id := range d.CoMentions() {
			have[pairKey(d.ID(), id)] = true
		}
	}
	var missing []coMentionEdge
	for _, e := range edges {
		if !have[pairKey(e.subject, e.object)] {
			missing = append(missing, e)
		}
	}
	return missing
}

// projectsForConceptIDs resolves a write's mention set (Concept/<slug> ids)
// against existing Project nodes (Project/<slug> — the slug join): the
// projects this write "mentions". Distinct, order-stable; a mention whose
// project does not exist yet is a concept mention, not a project one.
func projectsForConceptIDs(projects []Project, conceptIDs []string) []Project {
	byID := make(map[string]Project, len(projects))
	for _, p := range projects {
		byID[p.ID()] = p
	}
	var out []Project
	seen := map[string]bool{}
	for _, cid := range conceptIDs {
		slug, ok := strings.CutPrefix(cid, "Concept/")
		if !ok || slug == "" {
			continue
		}
		pid := "Project/" + slug
		if p, found := byID[pid]; found && !seen[pid] {
			seen[pid] = true
			out = append(out, p)
		}
	}
	return out
}

// projectIDsOf maps project docs back to their ids.
func projectIDsOf(docs []Project) []string {
	ids := make([]string, len(docs))
	for i, p := range docs {
		ids[i] = p.ID()
	}
	return ids
}

// applyCoMentionEdges lands the planned edges as ONE WOQL transaction —
// an AddTriple per edge in a single conjunction — so one event's
// derivation is one commit, and the store's Set dedupe makes a concurrent
// or repeated apply of the same pair insert nothing (no error either way).
func applyCoMentionEdges(c *Client, edges []coMentionEdge, author, message string) error {
	if len(edges) == 0 {
		return nil
	}
	adds := make([]map[string]any, 0, len(edges))
	for _, e := range edges {
		adds = append(adds, woqlAddTriple(e.subject, "co_mention", woqlValueNode(e.object)))
	}
	return c.WoqlUpdate(woqlAnd(adds...), author, message)
}

// requireCoMentionSchema gates writes of the predicate on the schema: an
// AddTriple against a class without the property fails the server-side
// schema check, so the backfill refuses with intent instead.
func requireCoMentionSchema(c *Client) error {
	schema, err := c.ListSchema()
	if err != nil {
		return err
	}
	for _, d := range schema {
		if typeOf(d) == "Class" && idOf(d) == "Project" {
			if _, ok := d["co_mention"]; !ok {
				return errors.New("Project.co_mention is missing from the schema — run aglog migrate 004 first (the backfill writes co_mention edges)")
			}
			return nil
		}
	}
	return errors.New("Project class not found in the schema")
}

// CmdBackfillComentions re-derives the co_mention edges of ALL historical
// writes: every existing Activity.mentions / Knowledge.about set is
// resolved against the CURRENT projects, and the union of per-write pair
// edges — minus what already exists — lands in one commit. Idempotent by
// construction: a complete database yields zero planned edges and lands no
// commit at all. Re-runnable by design: it also closes the windows the
// write-time derivation cannot (writes that predate the feature, and
// mentions of projects created only later). --dry-run reports the planned
// edges and writes nothing.
func CmdBackfillComentions(args []string) error {
	fs := flag.NewFlagSet("backfill-comentions", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "print the edges that would be derived; write nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: aglog backfill-comentions [--dry-run]")
	}
	c := NewClient(LoadConfig())
	if err := requireCoMentionSchema(c); err != nil {
		return err
	}
	projects, err := c.Projects()
	if err != nil {
		return err
	}
	activities, err := c.Activities()
	if err != nil {
		return err
	}
	knowledge, err := c.KnowledgeDocs()
	if err != nil {
		return err
	}

	// The union of per-write pair edges — a pair needs ONE write mentioning
	// both projects; shared neighbors never derive an edge (no transitive
	// closure: A–B and B–C do not make A–C).
	wanted := map[coMentionEdge]bool{}
	for _, a := range activities {
		for _, e := range coMentionEdgesFor(projectIDsOf(projectsForConceptIDs(projects, a.Mentions()))) {
			wanted[e] = true
		}
	}
	for _, k := range knowledge {
		for _, e := range coMentionEdgesFor(projectIDsOf(projectsForConceptIDs(projects, k.About()))) {
			wanted[e] = true
		}
	}
	edges := make([]coMentionEdge, 0, len(wanted))
	for e := range wanted {
		edges = append(edges, e)
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].subject != edges[j].subject {
			return edges[i].subject < edges[j].subject
		}
		return edges[i].object < edges[j].object
	})

	// The missing filter reads the CURRENT documents (fresh above).
	docsByID := make(map[string]Project, len(projects))
	for _, p := range projects {
		docsByID[p.ID()] = p
	}
	var involved []Project
	seen := map[string]bool{}
	for _, e := range edges {
		for _, id := range []string{e.subject, e.object} {
			if p, ok := docsByID[id]; ok && !seen[id] {
				seen[id] = true
				involved = append(involved, p)
			}
		}
	}
	missing := missingCoMentionEdges(involved, edges)

	if *dryRun {
		fmt.Printf("backfill co-mentions (dry-run): %d edge(s) to derive\n", len(missing))
		for _, e := range missing {
			fmt.Printf("  %s\n", coMentionEdgeString(e))
		}
		return nil
	}
	if len(missing) == 0 {
		fmt.Println("backfill co-mentions: 0 edge(s) to derive (already complete)")
		return nil
	}
	msgs := make([]string, 0, len(missing))
	for _, e := range missing {
		msgs = append(msgs, coMentionEdgeString(e))
	}
	if err := applyCoMentionEdges(c, missing, "aglog",
		"backfill co_mention: "+strings.Join(msgs, ", ")); err != nil {
		return err
	}
	fmt.Printf("backfill co-mentions: derived %d edge(s)\n", len(missing))
	for _, e := range missing {
		fmt.Printf("  %s\n", coMentionEdgeString(e))
	}
	return nil
}
