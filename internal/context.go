package internal

import (
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
)

// ScoreText counts how many terms occur (case-insensitively) in the haystack.
func ScoreText(haystack string, terms []string) int {
	h := strings.ToLower(haystack)
	n := 0
	for _, t := range terms {
		if strings.Contains(h, t) {
			n++
		}
	}
	return n
}

type scored struct {
	score int
	key   string // recency / secondary sort
	line  string
}

// ContextReport renders the top matches across Knowledge and Activities.
// Pure function — the command wrapper only fetches and filters.
func ContextReport(knowledge []Knowledge, activities []Activity, concepts []Concept, terms []string, limit int) string {
	if limit <= 0 {
		limit = 10
	}
	labels := map[string]string{}
	for _, c := range concepts {
		labels[c.ID()] = c.Label()
	}
	label := func(ids []string) string {
		var out []string
		for _, id := range ids {
			if l := labels[id]; l != "" {
				out = append(out, l)
			}
		}
		return strings.Join(out, ", ")
	}

	var ks, as []scored
	for _, k := range knowledge {
		s := ScoreText(k.Statement()+" "+k.Detail(), terms) + ScoreText(label(k.About()), terms)
		if s == 0 {
			continue
		}
		ks = append(ks, scored{s, k.At(), fmt.Sprintf("- [%s] %s (about: %s; %s)",
			k.ID(), k.Statement(), label(k.About()), k.At())})
	}
	for _, a := range activities {
		s := ScoreText(a.Summary()+" "+a.Detail(), terms)
		if s == 0 {
			continue
		}
		as = append(as, scored{s, a.At(), fmt.Sprintf("- [%s] %s: %s (%s)",
			a.ID(), a.Kind(), a.Summary(), a.At())})
	}
	render := func(header string, in []scored) string {
		sort.Slice(in, func(i, j int) bool {
			if in[i].score != in[j].score {
				return in[i].score > in[j].score
			}
			return in[i].key > in[j].key
		})
		var b strings.Builder
		if len(in) > 0 {
			fmt.Fprintf(&b, "## %s\n", header)
			for i, e := range in {
				if i >= limit {
					break
				}
				fmt.Fprintln(&b, e.line)
			}
		}
		return b.String()
	}
	return render("Knowledge", ks) + render("Activities", as)
}

// CmdContext prints prior knowledge/activities matching the query.
func CmdContext(args []string) error {
	fs := flag.NewFlagSet("context", flag.ExitOnError)
	count := fs.Int("count", 10, "max hits per section")
	// flag stops at the first non-flag argument, but the documented usage puts
	// the query first (`aglog context "query" --count 3`); move leading
	// positionals after the flags so both orders parse.
	i := 0
	for i < len(args) && !strings.HasPrefix(args[i], "-") {
		i++
	}
	args = append(args[i:], args[:i]...)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 || rest[0] == "" {
		return errors.New(`usage: aglog context "query terms"`)
	}
	terms := strings.Fields(strings.ToLower(rest[0]))

	c := NewClient(LoadConfig())
	knowledge, err := c.KnowledgeDocs()
	if err != nil {
		return err
	}
	activities, err := c.Activities()
	if err != nil {
		return err
	}
	concepts, err := c.Concepts()
	if err != nil {
		return err
	}
	fmt.Print(ContextReport(knowledge, activities, concepts, terms, *count))
	return nil
}
