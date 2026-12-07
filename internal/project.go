package internal

import (
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
)

// Project identity — the names/aliases strategy (migration 005).
//
// The rule: a project node's ID is its creation-time canonical slug
// (ProjectID — casefold + separator collapse), minted ONCE and never
// re-derived; `name` is the live display label and may change; every PAST
// name lives in the names set as a NameEntry carrying its validity
// interval. The aliases ARE the identity record — the write path resolves
// declared names against them (findProject), so a renamed-away or
// merged-away name attaches new writes to the surviving node instead of
// minting a fork. The commit log stays the provenance ledger: merges and
// renames land as ordinary commits with author + message via commit_info.
//
// Two commands own the mutations (the graph has no amend/delete surface —
// these are the sanctioned operator moves):
//
//	aglog project merge --from <slug> --into <slug> [--dry-run]
//	aglog project rename --project <slug> --name <new-name>

// --- resolution (the never-mint-twice rule) ----------------------------------

// findProject resolves a declared project NAME onto an existing node, so
// the same declared project never mints a second node. Precedence,
// deterministic:
//
//  1. the canonical slug id (Project/<slug>) — the exact identity; every
//     case/spacing variant of one declared name lands here (one GetOne);
//  2. a project whose CURRENT name slugifies to the declared slug — a
//     renamed node keeps its original id, so "Merge Old Prime" still
//     addresses Project/merge-old;
//  3. a NameEntry in any project's names history whose name slugifies to
//     the declared slug — the alias record: a merged-away or renamed-away
//     name attaches to the SURVIVOR (lowest project id wins a rare
//     multi-match).
//
// Returns "" when nothing matches (the caller creates at the slug id). A
// name that normalizes to an empty slug is refused here — no node may
// live at "Project/".
func findProject(c *Client, name string) (string, error) {
	id, err := ProjectID(name)
	if err != nil {
		return "", err
	}
	if _, found, err := c.GetOne(id); err != nil {
		return "", err
	} else if found {
		return id, nil // the exact slug id: the fast path AND the identity
	}
	slug := strings.TrimPrefix(id, "Project/")
	projects, err := c.Projects()
	if err != nil {
		return "", err
	}
	// Current-name matches outrank history aliases (a live label is the
	// stronger signal).
	for _, p := range projects {
		if Slugify(p.Name()) == slug {
			return p.ID(), nil
		}
	}
	var candidates []string
	for _, p := range projects {
		if len(p.Names()) == 0 {
			continue
		}
		candidates = append(candidates, p.Names()...)
	}
	if len(candidates) == 0 {
		return "", nil
	}
	entries, err := c.NameEntries()
	if err != nil {
		return "", err
	}
	byID := make(map[string]NameEntry, len(entries))
	for _, e := range entries {
		byID[e.ID()] = e
	}
	var matches []string
	for _, p := range projects {
		for _, eid := range p.Names() {
			if e, ok := byID[eid]; ok && Slugify(e.Name()) == slug {
				matches = append(matches, p.ID())
			}
		}
	}
	sort.Strings(matches)
	if len(matches) > 0 {
		return matches[0], nil
	}
	return "", nil
}

// resolveProjectLive resolves a command argument onto an EXISTING, LIVE
// project: the exact id, the canonical slug id, or a project whose
// CURRENT name matches — but NOT a names-history alias. Merge's operands
// are NODES, not names: after a merge the absorbed project's name is an
// alias ON the survivor — resolving --from by alias would turn a re-run
// into a self-merge instead of the clean not-found the idempotency
// contract requires (re-running a landed merge must error, not re-land).
func resolveProjectLive(c *Client, arg string) (Project, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return Project{}, errors.New("project argument is empty")
	}
	id := arg
	if !strings.HasPrefix(arg, "Project/") {
		slug, err := ProjectID(arg)
		if err != nil {
			return Project{}, err // the empty-slug refusal
		}
		id = slug
		if _, found, err := c.GetOne(id); err != nil {
			return Project{}, err
		} else if !found {
			// Not at the slug: a renamed node keeps its original id, so
			// look for the node whose CURRENT name slugifies to arg.
			projects, err := c.Projects()
			if err != nil {
				return Project{}, err
			}
			want := strings.TrimPrefix(slug, "Project/")
			id = ""
			for _, p := range projects {
				if Slugify(p.Name()) == want {
					id = p.ID()
					break
				}
			}
			if id == "" {
				return Project{}, errProjectNotFound(arg)
			}
		}
	}
	doc, found, err := c.GetOne(id)
	if err != nil {
		return Project{}, err
	}
	if !found || typeOf(doc) != "Project" {
		return Project{}, errProjectNotFound(id)
	}
	return parseProject(doc), nil
}

// resolveProjectArg resolves a command argument — a bare name/slug
// ("merge-old") or a full id ("Project/merge-old") — onto an EXISTING
// project, ALIAS-AWARE: the full write-path identity resolution
// (findProject), so `aglog project rename --project <old-name>` addresses
// the same node after renames. The project commands never mint: a name
// that resolves to nothing is the standard not-found error.
func resolveProjectArg(c *Client, arg string) (Project, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return Project{}, errors.New("project argument is empty")
	}
	id := arg
	if !strings.HasPrefix(arg, "Project/") {
		rid, err := findProject(c, arg)
		if err != nil {
			return Project{}, err // the empty-slug refusal
		}
		id = rid // "" → not found below
	}
	if id == "" {
		return Project{}, errProjectNotFound(arg)
	}
	doc, found, err := c.GetOne(id)
	if err != nil {
		return Project{}, err
	}
	if !found || typeOf(doc) != "Project" {
		return Project{}, errProjectNotFound(id)
	}
	return parseProject(doc), nil
}

// currentNameSince computes when a project's CURRENT name became current:
// the latest valid_to among its names-history entries (RFC 3339 strings
// compare chronologically), falling back to started_at, falling back to
// "" (unknown — the interval stays honestly open at that end). This is
// the valid_from of the history entry a rename or merge records for the
// label it is closing.
func currentNameSince(p Project, entries []NameEntry) string {
	mine := make(map[string]bool, len(p.Names()))
	for _, id := range p.Names() {
		mine[id] = true
	}
	latest := ""
	for _, e := range entries {
		if mine[e.ID()] && e.ValidTo() > latest {
			latest = e.ValidTo()
		}
	}
	if latest != "" {
		return latest
	}
	return p.StartedAt()
}

// --- merge -------------------------------------------------------------------

// coMentionReHome is one co_mention edge moving From → Into: the subject
// project holds the edge. dropOnly marks the case where the re-home would
// create a self-edge (the subject IS the target) — the edge is deleted
// and not re-added.
type coMentionReHome struct {
	subject  string
	dropOnly bool
}

// MergePlan is the computed merge: everything ONE WOQL transaction will
// move. Planned from fresh reads (the conditional-update discipline), and
// executed as a single all-or-nothing transaction whose referential
// integrity IS the delete gate: TerminusDB refuses the transaction with
// api:WOQLSchemaCheckFailure (witness deleted_object_still_referenced,
// probed live) when any reference to the old node would survive — so a
// reference class the plan failed to re-home aborts the whole merge
// atomically instead of dangling.
type MergePlan struct {
	From         Project           // the absorbed node (deleted)
	Into         Project           // the survivor
	Sessions     []Session         // sessions whose project edge moves From → Into
	ReposToAdd   []string          // From.repositories entries Into lacks (union, no loss)
	NamesToCarry []string          // From.names entries (Set-unioned into Into)
	CoAdds       []string          // From.co_mention values that survive on Into (self-edges dropped)
	CoReHomes    []coMentionReHome // other projects' co_mention edges pointing at From
	Alias        NameEntry         // From's name recorded on Into with its closed interval
}

// planProjectMerge reads the live state and computes the merge plan.
// Both operands resolve LIVE (resolveProjectLive): merged-away names are
// aliases on the survivor, not projects — a re-run of a landed merge is a
// clean not-found, never a self-merge.
func planProjectMerge(c *Client, fromArg, intoArg string) (*MergePlan, error) {
	from, err := resolveProjectLive(c, fromArg)
	if err != nil {
		return nil, err
	}
	into, err := resolveProjectLive(c, intoArg)
	if err != nil {
		return nil, err
	}
	if from.ID() == into.ID() {
		return nil, fmt.Errorf("cannot merge %s into itself (a merge absorbs one project into ANOTHER)", from.ID())
	}
	sessions, err := c.Sessions()
	if err != nil {
		return nil, err
	}
	projects, err := c.Projects()
	if err != nil {
		return nil, err
	}
	entries, err := c.NameEntries()
	if err != nil {
		return nil, err
	}

	plan := &MergePlan{From: from, Into: into}
	for _, s := range sessions {
		if s.ProjectID() == from.ID() {
			plan.Sessions = append(plan.Sessions, s)
		}
	}
	intoRepos := make(map[string]bool, len(into.Repositories()))
	for _, r := range into.Repositories() {
		intoRepos[r] = true
	}
	for _, r := range from.Repositories() {
		if !intoRepos[r] {
			plan.ReposToAdd = append(plan.ReposToAdd, r)
		}
	}
	for _, n := range from.Names() {
		plan.NamesToCarry = append(plan.NamesToCarry, n) // Set edges dedupe in-store
	}
	for _, v := range from.CoMentions() {
		if v != into.ID() && v != from.ID() {
			plan.CoAdds = append(plan.CoAdds, v)
		}
	}
	for _, p := range projects {
		if p.ID() == from.ID() {
			continue // From's own edges were planned above
		}
		for _, v := range p.CoMentions() {
			if v == from.ID() {
				plan.CoReHomes = append(plan.CoReHomes, coMentionReHome{
					subject: p.ID(), dropOnly: p.ID() == into.ID()})
				break
			}
		}
	}
	sort.Slice(plan.CoReHomes, func(i, j int) bool { return plan.CoReHomes[i].subject < plan.CoReHomes[j].subject })

	// The alias: From's name at merge time, closed at the merge timestamp,
	// opened when that name became current.
	validFrom := currentNameSince(from, entries)
	validTo := nowUTC()
	plan.Alias = NameEntry{
		id:        NameEntryID(into.ID(), from.Name(), validFrom, validTo),
		name:      from.Name(),
		validFrom: validFrom,
		validTo:   validTo,
	}
	return plan, nil
}

// mergeWoql builds the ONE transaction (probed live on 12.1.0-rc5): an Or
// of independent branches, each guarded by a read conjunct so a vanished
// precondition degrades to a no-op branch instead of failing the whole
// transaction:
//
//   - the session re-home branch is SET-AT-A-TIME: the read binds every
//     session on From and the delete+add fire per binding (variable
//     subjects);
//   - one guarded branch per co_mention edge pointing at From;
//   - the one-shot body (guarded by From's type edge — exactly one
//     solution): the Set unions, the alias NameEntry created inline (its
//     required name and the names edge land in the SAME transaction — a
//     document is just its triples), and the type edge deleted;
//   - the wholesale property delete: every remaining property triple of
//     From bound set-at-a-time and deleted (variable predicate — the
//     type edge included; deleting the same triple twice is a no-op).
//
// If ANY reference to From survives the transaction's post-state (a
// concurrent writer attached one mid-flight, or a reference class this
// plan does not know), the engine's referential integrity refuses the
// WHOLE transaction — the merge is all-or-nothing by construction.
func mergeWoql(p *MergePlan) map[string]any {
	from, into := p.From.ID(), p.Into.ID()
	branches := make([]map[string]any, 0, 3+len(p.CoReHomes))

	// Sessions: re-home every one, set-at-a-time.
	sv := woqlNodeVar("S")
	branches = append(branches, woqlAnd(
		woqlTriple(sv, woqlNodeConst("project"), woqlValueNode(from)),
		woqlDeleteTripleVar(sv, "project", woqlValueNode(from)),
		woqlAddTripleVar(sv, "project", woqlValueNode(into)),
	))

	// Other projects' co_mention edges pointing at From.
	for _, rh := range p.CoReHomes {
		guard := woqlTriple(woqlNodeConst(rh.subject), woqlNodeConst("co_mention"), woqlValueNode(from))
		del := woqlDeleteTriple(rh.subject, "co_mention", woqlValueNode(from))
		if rh.dropOnly {
			branches = append(branches, woqlAnd(guard, del))
			continue
		}
		branches = append(branches, woqlAnd(guard, del,
			woqlAddTriple(rh.subject, "co_mention", woqlValueNode(into))))
	}

	// The one-shot body, guarded by From's type edge (exactly one solution).
	body := []map[string]any{
		woqlTriple(woqlNodeConst(from), woqlNodeConst("rdf:type"), woqlValueNode("@schema:Project")),
	}
	for _, r := range p.ReposToAdd {
		body = append(body, woqlAddTriple(into, "repositories", woqlValueNode(r)))
	}
	for _, n := range p.NamesToCarry {
		body = append(body, woqlAddTriple(into, "names", woqlValueNode(n)))
	}
	for _, v := range p.CoAdds {
		body = append(body, woqlAddTriple(into, "co_mention", woqlValueNode(v)))
	}
	body = append(body, nameEntryAdds(into, p.Alias)...)
	body = append(body, woqlDeleteTriple(from, "rdf:type", woqlValueNode("@schema:Project")))
	branches = append(branches, woqlAnd(body...))

	// The wholesale property delete — every property edge of From,
	// set-at-a-time (variable predicate; the type edge rides here too).
	pv, vv := woqlNodeVar("P"), woqlValueVar("V")
	branches = append(branches, woqlAnd(
		woqlTriple(woqlNodeConst(from), pv, vv),
		map[string]any{"@type": "DeleteTriple",
			"subject":   woqlNodeConst(from),
			"predicate": pv,
			"object":    vv}))
	return woqlOr(branches...)
}

// nameEntryAdds builds the inline-creation triples of one NameEntry plus
// the project's names edge — a document is its triples, so the entry and
// its edge land in the SAME transaction as the mutation recording it.
func nameEntryAdds(projectID string, e NameEntry) []map[string]any {
	adds := []map[string]any{
		woqlAddTriple(e.ID(), "rdf:type", woqlValueNode("@schema:NameEntry")),
		woqlAddTriple(e.ID(), "name", woqlLiteral(e.Name())),
	}
	if e.ValidFrom() != "" {
		adds = append(adds, woqlAddTriple(e.ID(), "valid_from", woqlDateTime(e.ValidFrom())))
	}
	if e.ValidTo() != "" {
		adds = append(adds, woqlAddTriple(e.ID(), "valid_to", woqlDateTime(e.ValidTo())))
	}
	return append(adds, woqlAddTriple(projectID, "names", woqlValueNode(e.ID())))
}

// mergeMessage is the merge's provenance in the commit log.
func mergeMessage(p *MergePlan) string {
	return fmt.Sprintf("project merge: %s -> %s (%d sessions re-homed, %d repositories unioned, %d co_mention re-homed, %d names carried; alias %q recorded)",
		p.From.ID(), p.Into.ID(), len(p.Sessions), len(p.ReposToAdd),
		len(p.CoReHomes), len(p.NamesToCarry), p.Alias.Name())
}

// applyProjectMerge lands the plan as ONE atomic WOQL transaction.
func applyProjectMerge(c *Client, p *MergePlan, author string) error {
	return c.WoqlUpdate(mergeWoql(p), author, mergeMessage(p))
}

// --- rename ------------------------------------------------------------------

// RenamePlan is one computed rename: the label moves, the ID never does,
// and the closed label lands in the names set as a history entry in the
// SAME commit. Entry.ID() == "" marks the computed no-op (the label is
// already the requested name — nothing to write).
type RenamePlan struct {
	Project Project
	NewName string
	Entry   NameEntry
}

func (p *RenamePlan) noop() bool { return p.Entry.ID() == "" }

// planProjectRenameFrom reads the live state (a fresh project doc) and
// computes the rename plan.
func planProjectRenameFrom(c *Client, p Project, newName string) (*RenamePlan, error) {
	if p.Name() == newName {
		return &RenamePlan{Project: p, NewName: newName}, nil
	}
	entries, err := c.NameEntries()
	if err != nil {
		return nil, err
	}
	validFrom := currentNameSince(p, entries)
	validTo := nowUTC()
	return &RenamePlan{Project: p, NewName: newName,
		Entry: NameEntry{
			id:        NameEntryID(p.ID(), p.Name(), validFrom, validTo),
			name:      p.Name(),
			validFrom: validFrom,
			validTo:   validTo,
		}}, nil
}

// planProjectRename resolves the argument and computes the plan.
func planProjectRename(c *Client, projectArg, newName string) (*RenamePlan, error) {
	p, err := resolveProjectArg(c, projectArg)
	if err != nil {
		return nil, err
	}
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return nil, errors.New("the new project name is empty")
	}
	if _, err := ProjectID(newName); err != nil {
		return nil, err // the empty-slug refusal — a label needs letters/digits
	}
	return planProjectRenameFrom(c, p, newName)
}

// renameWoql builds the rename transaction — the 18j conditional replace
// (Or(swap-on-matched-old, guarded-add)) with the history-entry writes
// riding BOTH branches, so the label change and its identity record are
// ONE commit and can never diverge. A concurrent rename that changed the
// label between read and write fails both branches (zero solutions,
// inserts 0) and the transaction writes NOTHING.
func renameWoql(p *RenamePlan) map[string]any {
	subject := woqlNodeConst(p.Project.ID())
	addNew := woqlAddTriple(p.Project.ID(), "name", woqlLiteral(p.NewName))
	entryAdds := nameEntryAdds(p.Project.ID(), p.Entry)
	return woqlOr(
		woqlAnd(append([]map[string]any{
			woqlTriple(subject, woqlNodeConst("name"), woqlLiteral(p.Project.Name())),
			woqlDeleteTriple(p.Project.ID(), "name", woqlLiteral(p.Project.Name())),
			addNew}, entryAdds...)...),
		woqlAnd(append([]map[string]any{
			woqlNot(woqlTriple(subject, woqlNodeConst("name"), woqlValueVar("Any"))),
			addNew}, entryAdds...)...),
	)
}

// applyProjectRename lands the rename with the bounded conflict retry
// (the applyConditional discipline, inlined because the history-entry
// writes must share the transaction): inserts 0 means a concurrent writer
// changed the label — re-read, re-plan (a concurrent writer that already
// applied our name is an idempotent win), retry bounded at
// maxConflictAttempts.
func applyProjectRename(c *Client, plan *RenamePlan, author string) error {
	for attempt := 1; ; attempt++ {
		inserts, err := c.WoqlUpdateCounted(renameWoql(plan), author,
			fmt.Sprintf("project rename: %s %q -> %q", plan.Project.ID(), plan.Project.Name(), plan.NewName))
		if err != nil {
			return err
		}
		if inserts > 0 {
			return nil
		}
		doc, found, err := c.GetOne(plan.Project.ID())
		if err != nil {
			return err
		}
		if !found {
			return errProjectNotFound(plan.Project.ID())
		}
		if str(doc, "name") == plan.NewName {
			return nil // a concurrent writer already applied our rename — idempotent
		}
		if attempt >= maxConflictAttempts {
			return sentinelErrorf(ErrConcurrentUpdate,
				"%s: name still contested after %d attempts", plan.Project.ID(), maxConflictAttempts)
		}
		next, err := planProjectRenameFrom(c, parseProject(doc), plan.NewName)
		if err != nil {
			return err
		}
		plan = next
	}
}

// --- CLI -----------------------------------------------------------------------

// CmdProject dispatches `aglog project merge|rename`.
func CmdProject(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: aglog project merge --from <slug> --into <slug> [--dry-run] | aglog project rename --project <slug> --name <new-name>")
	}
	switch args[0] {
	case "merge":
		return projectMerge(args[1:])
	case "rename":
		return projectRename(args[1:])
	default:
		return fmt.Errorf("unknown project subcommand %q (usage: aglog project merge|rename)", args[0])
	}
}

// sessionAuthor returns the active session's actor (the log/know writer
// convention) or "aglog" outside any session.
func sessionAuthor() string {
	if st, found, err := ReadState(); err == nil && found && st.Actor != "" {
		return st.Actor
	}
	return "aglog"
}

// projectMerge implements `aglog project merge --from <slug> --into
// <slug> [--dry-run]`: ONE atomic transaction re-homes every reference,
// unions the Set properties, records the old name as an alias with its
// validity interval, and deletes the old node. --dry-run reports the
// counts per class and writes nothing. Re-running a landed merge errors
// cleanly at resolution (the old node no longer exists).
func projectMerge(args []string) error {
	fs := flag.NewFlagSet("project merge", flag.ExitOnError)
	from := fs.String("from", "", "the project to absorb (name, slug or Project/<slug>) — its node is deleted")
	into := fs.String("into", "", "the surviving project (name, slug or Project/<slug>)")
	dryRun := fs.Bool("dry-run", false, "report what would move (counts per class); write nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || *into == "" {
		return errors.New("project merge requires --from and --into")
	}
	c := NewClient(LoadConfig())
	plan, err := planProjectMerge(c, *from, *into)
	if err != nil {
		return err
	}
	if *dryRun {
		fmt.Printf("project merge (dry-run — writes nothing): %s -> %s\n", plan.From.ID(), plan.Into.ID())
		fmt.Printf("  sessions re-homed:        %d\n", len(plan.Sessions))
		fmt.Printf("  repositories unioned:     %d\n", len(plan.ReposToAdd))
		fmt.Printf("  co_mention edges re-homed: %d\n", len(plan.CoReHomes))
		fmt.Printf("  names carried:            %d (+1 alias %q)\n", len(plan.NamesToCarry), plan.From.Name())
		fmt.Printf("  deleted:                  %s\n", plan.From.ID())
		return nil
	}
	if err := applyProjectMerge(c, plan, sessionAuthor()); err != nil {
		return err
	}
	// Belt-and-braces verify (the transaction is atomic and the engine
	// asserted zero remaining references — a post-read gives the
	// operator a pointed error instead of a silent half-state).
	if _, found, err := c.GetOne(plan.From.ID()); err != nil {
		return err
	} else if found {
		return fmt.Errorf("merge transaction reported success but %s still exists — nothing else moved either (the transaction is atomic); re-run is safe", plan.From.ID())
	}
	fmt.Printf("merged %s into %s\n", plan.From.ID(), plan.Into.ID())
	fmt.Printf("  sessions re-homed:        %d\n", len(plan.Sessions))
	fmt.Printf("  repositories unioned:     %d\n", len(plan.ReposToAdd))
	fmt.Printf("  co_mention edges re-homed: %d\n", len(plan.CoReHomes))
	fmt.Printf("  names carried:            %d (+1 alias %q recorded)\n", len(plan.NamesToCarry), plan.From.Name())
	fmt.Printf("  deleted:                  %s\n", plan.From.ID())
	return nil
}

// projectRename implements `aglog project rename --project <slug> --name
// <new-name>`: the display label moves, the ID NEVER does (the slug is
// the identity), and the closed label lands in the names set in the same
// commit. Renaming to the current name is a no-op (no commit).
func projectRename(args []string) error {
	fs := flag.NewFlagSet("project rename", flag.ExitOnError)
	project := fs.String("project", "", "the project to rename (name, slug or Project/<slug>) — the ID never changes, only the label")
	name := fs.String("name", "", "the new display name; the old one is recorded in names history with its validity interval")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *project == "" || *name == "" {
		return errors.New("project rename requires --project and --name")
	}
	c := NewClient(LoadConfig())
	plan, err := planProjectRename(c, *project, *name)
	if err != nil {
		return err
	}
	if plan.noop() {
		fmt.Printf("project %s is already named %q (no rename, no commit)\n", plan.Project.ID(), plan.NewName)
		return nil
	}
	oldLabel := plan.Project.Name()
	if err := applyProjectRename(c, plan, sessionAuthor()); err != nil {
		return err
	}
	fmt.Printf("renamed %s: %q -> %q (history entry %s recorded; the id is the identity and never changes)\n",
		plan.Project.ID(), oldLabel, plan.NewName, plan.Entry.ID())
	return nil
}
