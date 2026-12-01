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
	knowledge, activities, concepts, err := contextDocs(c, rest[0], *count)
	if err != nil {
		return err
	}
	fmt.Print(ContextReport(knowledge, activities, concepts, terms, *count))
	return nil
}

// contextDocs gathers ContextReport's inputs: every Concept (labels render
// alongside knowledge) plus the Knowledge/Activity candidates for the query.
// Candidates come from /api/search (hybrid) when it is available; a search
// error OR an empty search result falls back to the full List — the
// pre-search behavior, unchanged. Vector indexing is asynchronous, so a
// freshly committed document can answer HTTP 200 with zero hits while the
// index catches up; the term path is always correct, so empty means
// "fall back", never "render nothing". With at least one search hit the
// search path stands. The rendered report shape is identical on both
// paths: ContextReport still scores and ranks the candidates client-side.
func contextDocs(c *Client, q string, limit int) ([]Knowledge, []Activity, []Concept, error) {
	concepts, err := c.Concepts()
	if err != nil {
		return nil, nil, nil, err
	}
	knowledge, activities, serr := searchDocs(c, q, limit)
	if serr == nil && (len(knowledge) > 0 || len(activities) > 0) {
		return knowledge, activities, concepts, nil
	}
	if knowledge, err = c.KnowledgeDocs(); err != nil {
		return nil, nil, nil, err
	}
	if activities, err = c.Activities(); err != nil {
		return nil, nil, nil, err
	}
	return knowledge, activities, concepts, nil
}

// searchDocs fetches the query's top search hits and loads their documents.
// The hit window is 2×limit: ContextReport caps each section at limit and
// re-ranks by term score, so a 2× window feeds both sections.
func searchDocs(c *Client, q string, limit int) ([]Knowledge, []Activity, error) {
	hits, err := c.Search(q, SearchHybrid, []string{"Knowledge", "Activity"}, 2*limit)
	if err != nil {
		return nil, nil, err
	}
	var ks []Knowledge
	var as []Activity
	for _, h := range hits {
		raw, found, err := c.GetOne(h.ID)
		if err != nil {
			return nil, nil, err
		}
		if !found {
			continue // deleted between search and fetch
		}
		switch typeOf(raw) {
		case "Knowledge":
			ks = append(ks, parseKnowledge(raw))
		case "Activity":
			as = append(as, parseActivity(raw))
		}
	}
	return ks, as, nil
}
