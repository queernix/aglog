package internal

import (
	"flag"
	"fmt"
	"sort"
	"strings"
	"time"
)

// BuildReviewReport renders the markdown curation report from the structured
// findings — the CLI view of the same computation the Desktop API serves.
// Pure: it runs the in-memory findings producer + renderer over typed slices
// (no server), so CLI output stays byte-identical.
func BuildReviewReport(projects []Project, sessions []Session, activities []Activity,
	knowledge []Knowledge, concepts []Concept, now time.Time, days int) string {
	rf := ReviewFromDocs(projects, sessions, activities, knowledge, concepts, now, days)

	var b strings.Builder
	fmt.Fprintf(&b, "# Activity graph review — %s\n\n", now.Format("2006-01-02"))
	fmt.Fprintf(&b, "## Health\n- projects: %d, sessions: %d, activities: %d, knowledge: %d, concepts: %d\n\n",
		rf.Counts["projects"], rf.Counts["sessions"], rf.Counts["activities"],
		rf.Counts["knowledge"], rf.Counts["concepts"])

	groups := map[string][]Finding{}
	for _, f := range rf.Findings {
		groups[f.Kind] = append(groups[f.Kind], f)
	}
	sections := []struct{ kind, title string }{
		{"orphan_concept", "Orphan concepts"},
		{"knowledge_without_concepts", "Knowledge without concepts"},
		{"activity_without_mentions", "Activities without mentions"},
		{"activity_without_outcome", "Activities without outcomes"},
		{"stale_project", "Stale projects"},
	}
	for _, sec := range sections {
		fs := groups[sec.kind]
		fmt.Fprintf(&b, "## %s (%d)\n", sec.title, len(fs))
		if len(fs) == 0 {
			fmt.Fprintln(&b, "- none")
		}
		for _, f := range fs {
			switch sec.kind {
			case "orphan_concept":
				fmt.Fprintf(&b, "- `%s` (%s)\n  → aglog link Activity/<id> mentions %s\n",
					f.Label, f.Subject, deref(f.SuggestedObject))
			case "knowledge_without_concepts":
				fmt.Fprintf(&b, "- %s: %q\n  → aglog link %s about Concept/<label>\n", f.Subject, f.Label, f.Subject)
			case "activity_without_mentions":
				fmt.Fprintf(&b, "- %s: %q\n  → aglog link %s mentions Concept/<label>\n", f.Subject, f.Label, f.Subject)
			case "activity_without_outcome":
				// no link predicate fixes a missing outcome — the hint
				// points at the flag that records it
				fmt.Fprintf(&b, "- %s: %q\n  → re-log with --outcome ok|failed|blocked (prose in the summary is unqueryable)\n", f.Subject, f.Label)
			case "stale_project":
				fmt.Fprintf(&b, "- %s (%s) — %s\n", f.Label, f.Subject, f.Hint)
			}
		}
		fmt.Fprintln(&b)
	}

	fmt.Fprintf(&b, "## Concept usage\n")
	type usage struct {
		label, id string
		n         int
	}
	var ranked []usage
	for _, c := range concepts {
		ranked = append(ranked, usage{c.Label(), c.ID(), rf.ConceptUsage[c.ID()]})
	}
	// TOTAL order: count DESC, then label ASC (Task 18i tie-break). A
	// count-only sort leaves ties to the concepts slice's order — the DB
	// listing order — so the report would depend on DB iteration order,
	// which legitimately differs between the live database and its
	// compacted replay. Labels are unique per Concept (the id is the
	// Slugify'd label), so count+label is total.
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].n != ranked[j].n {
			return ranked[i].n > ranked[j].n
		}
		return ranked[i].label < ranked[j].label
	})
	for _, r := range ranked {
		fmt.Fprintf(&b, "- %s (%s): %d use(s)\n", r.label, r.id, r.n)
	}
	return b.String()
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// CmdReview prints the curation report.
func CmdReview(args []string) error {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	days := fs.Int("days", 7, "window for staleness/mention checks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c := NewClient(LoadConfig())
	projects, sessions, activities, knowledge, concepts, err := FetchReviewDocs(c)
	if err != nil {
		return err
	}
	fmt.Print(BuildReviewReport(projects, sessions, activities, knowledge, concepts, time.Now().UTC(), *days))
	return nil
}
