package internal

import (
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
)

// predicateCardinality: true = Set (append, dedup), false = single-valued (overwrite).
var predicateCardinality = map[string]bool{
	"mentions": true, "produced": true, "related_to": true, "about": true,
	"part_of": false, "supersedes": false, "discovered_in": false,
	"project": false, "session": false, "agent": false,
}

func allowedPredicates() string {
	var ps []string
	for p := range predicateCardinality {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	return strings.Join(ps, ", ")
}

// CmdLink adds one edge between existing documents.
func CmdLink(args []string) error {
	fs := flag.NewFlagSet("link", flag.ExitOnError)
	authorFlag := fs.String("author", "", "commit author (default: current session agent)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 3 {
		return errors.New("usage: aglog link <subject-id> <predicate> <object-id>")
	}
	subject, pred, object := rest[0], rest[1], rest[2]

	isSet, ok := predicateCardinality[pred]
	if !ok {
		return fmt.Errorf("unknown predicate %q (allowed: %s)", pred, allowedPredicates())
	}

	c := NewClient(LoadConfig())
	doc, found, err := c.GetOne(subject)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("subject %s not found", subject)
	}

	if isSet {
		cur := idList(doc, pred)
		for _, e := range cur {
			if e == object {
				fmt.Printf("already linked %s --%s--> %s\n", subject, pred, object)
				return nil
			}
		}
		doc[pred] = append(cur, object)
	} else {
		doc[pred] = object
	}

	author := *authorFlag
	if author == "" {
		if st, ok, _ := ReadState(); ok && st.Agent != "" {
			author = st.Agent
		}
	}
	if author == "" {
		author = "aglog"
	}
	if err := c.Replace(doc, author, fmt.Sprintf("link %s %s %s", subject, pred, object)); err != nil {
		return err
	}
	fmt.Printf("linked %s --%s--> %s\n", subject, pred, object)
	return nil
}
