package internal

import (
	"encoding/json"
	"flag"
	"os"
)

type Node struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

type Link struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Rel    string `json:"rel"`
}

// GraphJSON is the node-link wire DTO (Desktop API /graph, spec §3.2).
type GraphJSON struct {
	Nodes []Node `json:"nodes"`
	Links []Link `json:"links"`
}

// BuildGraph flattens the typed documents into node-link JSON.
// Edge direction = triple direction: (subject, predicate, object) → source→target.
func BuildGraph(agents []Agent, projects []Project, sessions []Session, activities []Activity,
	knowledge []Knowledge, concepts []Concept, artifacts []Artifact) GraphJSON {
	g := GraphJSON{Nodes: []Node{}, Links: []Link{}}
	add := func(doc Document, label string) {
		g.Nodes = append(g.Nodes, Node{ID: doc.ID(), Type: doc.Type(), Label: label})
	}
	for _, a := range agents {
		add(a, a.Name())
	}
	for _, p := range projects {
		add(p, p.Name())
	}
	for _, s := range sessions {
		at := s.StartedAt()
		if len(at) >= 10 {
			at = at[:10]
		}
		add(s, "session "+at)
	}
	for _, a := range activities {
		add(a, a.Kind()+": "+truncate(a.Summary(), 44))
	}
	for _, k := range knowledge {
		add(k, truncate(k.Statement(), 56))
	}
	for _, c := range concepts {
		add(c, c.Label())
	}
	for _, art := range artifacts {
		add(art, truncate(art.Path(), 44))
	}

	link := func(subject, pred, object string) {
		if subject != "" && object != "" {
			g.Links = append(g.Links, Link{Source: subject, Target: object, Rel: pred})
		}
	}
	for _, s := range sessions {
		link(s.ID(), "agent", s.AgentID())
		link(s.ID(), "project", s.ProjectID())
	}
	for _, a := range activities {
		link(a.ID(), "session", a.SessionID())
		link(a.ID(), "part_of", a.PartOf())
		for _, t := range a.Mentions() {
			link(a.ID(), "mentions", t)
		}
		for _, t := range a.Produced() {
			link(a.ID(), "produced", t)
		}
		for _, t := range a.RelatedTo() {
			link(a.ID(), "related_to", t)
		}
	}
	for _, k := range knowledge {
		link(k.ID(), "discovered_in", k.DiscoveredIn())
		for _, t := range k.About() {
			link(k.ID(), "about", t)
		}
		link(k.ID(), "supersedes", k.Supersedes())
	}
	return g
}

// GraphOptions filters FetchGraph.
type GraphOptions struct {
	Days      int    // 0 = all time
	ProjectID string // "" = all projects
}

// FetchGraph collects all seven document types, applies filters, and builds
// the node-link JSON. Single data path for `aglog graph` and the Desktop API.
func FetchGraph(c *Client, opts GraphOptions) (GraphJSON, error) {
	agents, err := c.Agents()
	if err != nil {
		return GraphJSON{}, err
	}
	projects, err := c.Projects()
	if err != nil {
		return GraphJSON{}, err
	}
	sessions, err := c.Sessions()
	if err != nil {
		return GraphJSON{}, err
	}
	activities, err := c.Activities()
	if err != nil {
		return GraphJSON{}, err
	}
	knowledge, err := c.KnowledgeDocs()
	if err != nil {
		return GraphJSON{}, err
	}
	concepts, err := c.Concepts()
	if err != nil {
		return GraphJSON{}, err
	}
	artifacts, err := c.Artifacts()
	if err != nil {
		return GraphJSON{}, err
	}

	if opts.ProjectID != "" {
		keepSessions := map[string]bool{}
		keptSessions := []Session{}
		for _, s := range sessions {
			if s.ProjectID() == opts.ProjectID {
				keptSessions = append(keptSessions, s)
				keepSessions[s.ID()] = true
			}
		}
		sessions = keptSessions
		keptActs := map[string]bool{}
		keptActivities := []Activity{}
		for _, a := range activities {
			if keepSessions[a.SessionID()] {
				keptActivities = append(keptActivities, a)
				keptActs[a.ID()] = true
			}
		}
		activities = keptActivities
		keptKnowledge := []Knowledge{}
		for _, k := range knowledge {
			if k.DiscoveredIn() != "" && keptActs[k.DiscoveredIn()] {
				keptKnowledge = append(keptKnowledge, k)
			}
		}
		knowledge = keptKnowledge
	}
	if opts.Days > 0 {
		cutoff := timeNowUTCAddDays(-opts.Days)
		activities = activitiesAfter(activities, cutoff)
		knowledge = knowledgeAfter(knowledge, cutoff)
	}
	return BuildGraph(agents, projects, sessions, activities, knowledge, concepts, artifacts), nil
}

// CmdGraph prints node-link JSON, optionally limited to a recency window.
func CmdGraph(args []string) error {
	fs := flag.NewFlagSet("graph", flag.ExitOnError)
	days := fs.Int("days", 0, "only activities/knowledge newer than N days (0 = all)")
	project := fs.String("project", "", "restrict to one project id (Project/<slug>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	g, err := FetchGraph(NewClient(LoadConfig()), GraphOptions{Days: *days, ProjectID: *project})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(g)
}
