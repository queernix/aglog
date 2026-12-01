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
	dist  float64 // search-path distance (tiebreak); 0 when not from search
	key   string  // recency / secondary sort
	line  string
}

// ContextReport renders the top matches across Knowledge and Activities.
// Pure function — the command wrapper only fetches and filters.
//
// searchDist carries the search-path signal (F1): a map of document id →
// search distance for every candidate that arrived as a /api/search hit.
// On that path a candidate renders regardless of its term score — a
// semantic-only hit (zero term overlap) must not be silently dropped — and
// ranking is term score first, search distance as the tiebreak (smaller =
// nearer), recency last. A nil searchDist is the pure term path: candidates
// with a term score of 0 are dropped and ties break on recency only —
// byte-identical to the pre-search renderer.
func ContextReport(knowledge []Knowledge, activities []Activity, concepts []Concept, terms []string, limit int, searchDist map[string]float64) string {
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
		d, hit := searchDist[k.ID()]
		if s == 0 && !hit {
			continue
		}
		ks = append(ks, scored{s, d, k.At(), fmt.Sprintf("- [%s] %s (about: %s; %s)",
			k.ID(), k.Statement(), label(k.About()), k.At())})
	}
	for _, a := range activities {
		s := ScoreText(a.Summary()+" "+a.Detail(), terms)
		d, hit := searchDist[a.ID()]
		if s == 0 && !hit {
			continue
		}
		as = append(as, scored{s, d, a.At(), fmt.Sprintf("- [%s] %s: %s (%s)",
			a.ID(), a.Kind(), a.Summary(), a.At())})
	}
	render := func(header string, in []scored) string {
		sort.Slice(in, func(i, j int) bool {
			if in[i].score != in[j].score {
				return in[i].score > in[j].score
			}
			if searchDist != nil && in[i].dist != in[j].dist {
				return in[i].dist < in[j].dist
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
	knowledge, activities, concepts, searchDist, err := contextDocs(c, rest[0], *count)
	if err != nil {
		return err
	}
	fmt.Print(ContextReport(knowledge, activities, concepts, terms, *count, searchDist))
	return nil
}

// contextDocs gathers ContextReport's inputs: every Concept (labels render
// alongside knowledge) plus the Knowledge/Activity candidates for the query
// and, on the search path, the hit distances (ContextReport's search signal).
// Candidates come from /api/search (hybrid) when it is available; a search
// error OR an empty search result falls back to the full List — the
// pre-search behavior, unchanged (nil distances). Vector indexing is
// asynchronous, so a freshly committed document can answer HTTP 200 with
// zero hits while the index catches up; the term path is always correct, so
// empty means "fall back", never "render nothing". With at least one search
// hit the search path stands and its hits render regardless of term score
// (the renderer floors at search membership). The rendered report shape is
// identical on both paths: ContextReport still ranks the candidates
// client-side.
func contextDocs(c *Client, q string, limit int) ([]Knowledge, []Activity, []Concept, map[string]float64, error) {
	concepts, err := c.Concepts()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	knowledge, activities, dist, serr := searchDocs(c, q, limit)
	if serr == nil && (len(knowledge) > 0 || len(activities) > 0) {
		return knowledge, activities, concepts, dist, nil
	}
	if knowledge, err = c.KnowledgeDocs(); err != nil {
		return nil, nil, nil, nil, err
	}
	if activities, err = c.Activities(); err != nil {
		return nil, nil, nil, nil, err
	}
	return knowledge, activities, concepts, nil, nil
}

// searchDocs fetches the query's top search hits, loads their documents and
// returns their distances (id → distance) for ContextReport's search signal.
// The hit window is 2×limit: ContextReport caps each section at limit and
// re-ranks by term score, so a 2× window feeds both sections.
func searchDocs(c *Client, q string, limit int) ([]Knowledge, []Activity, map[string]float64, error) {
	hits, err := c.Search(q, SearchHybrid, []string{"Knowledge", "Activity"}, 2*limit)
	if err != nil {
		return nil, nil, nil, err
	}
	var ks []Knowledge
	var as []Activity
	dist := map[string]float64{}
	for _, h := range hits {
		raw, found, err := c.GetOne(h.ID)
		if err != nil {
			return nil, nil, nil, err
		}
		if !found {
			continue // deleted between search and fetch
		}
		dist[h.ID] = h.Distance
		switch typeOf(raw) {
		case "Knowledge":
			ks = append(ks, parseKnowledge(raw))
		case "Activity":
			as = append(as, parseActivity(raw))
		}
	}
	return ks, as, dist, nil
}
