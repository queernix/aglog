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
	// Identities materialize on Actor nodes only (migration 006): the
	// handles with their contexts — the identity display the client
	// inspector renders. nil on every other node and on identity-less
	// actors (omitempty).
	Identities []NodeIdentity `json:"identities,omitempty"`
	// OperatedBy (migration 006) is the tenancy edge — the human actor
	// whose context this agent runs in. Also rendered as an operated_by
	// link; "" omits the field.
	OperatedBy string `json:"operated_by,omitempty"`
}

// NodeIdentity is one materialized identity handle on an Actor node
// (spec §3.2): the handle + the development context it belongs to.
type NodeIdentity struct {
	Handle  string `json:"handle"`
	Context string `json:"context,omitempty"`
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
// Activity→actor edges render ONLY on deviation from the session primary
// (Task 18g): every activity carries actors=[primary] by default, so
// rendering all of them would add an uninformative edge to nearly every
// node; the deviation edge is the signal. identityEntries (migration 006)
// materialize onto Actor nodes (unreferenced entry ids are skipped); the
// operated_by tenancy edge renders as the 16th link predicate.
func BuildGraph(actors []Actor, projects []Project, sessions []Session, activities []Activity,
	knowledge []Knowledge, concepts []Concept, artifacts []Artifact, repositories []Repository,
	identityEntries []IdentityEntry) GraphJSON {
	g := GraphJSON{Nodes: []Node{}, Links: []Link{}}
	add := func(doc Document, label string) {
		g.Nodes = append(g.Nodes, Node{ID: doc.ID(), Type: doc.Type(), Label: label})
	}
	// entryByID materializes Actor.identities (migration 006): the entries
	// carry handle+context; the actor doc carries only the entry-id refs.
	// Unmaterialized refs are skipped (the buildProjectsList precedent).
	entryByID := map[string]IdentityEntry{}
	for _, e := range identityEntries {
		entryByID[e.ID()] = e
	}
	for _, a := range actors {
		n := Node{ID: a.ID(), Type: a.Type(), Label: a.Name(), OperatedBy: a.OperatedBy()}
		for _, eid := range a.Identities() {
			if e, ok := entryByID[eid]; ok {
				n.Identities = append(n.Identities, NodeIdentity{Handle: e.Handle(), Context: e.Context()})
			}
		}
		g.Nodes = append(g.Nodes, n)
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
	for _, r := range repositories {
		add(r, r.Name()) // 8th node kind (Task 18e): label = canonical name
	}

	link := func(subject, pred, object string) {
		if subject != "" && object != "" {
			g.Links = append(g.Links, Link{Source: subject, Target: object, Rel: pred})
		}
	}
	// 16th link predicate (migration 006): the Actor→Actor tenancy edge —
	// the agent and the human whose context it runs in.
	for _, a := range actors {
		link(a.ID(), "operated_by", a.OperatedBy())
	}
	for _, s := range sessions {
		link(s.ID(), "actor", s.ActorID())
		link(s.ID(), "project", s.ProjectID())
		link(s.ID(), "repository", s.RepositoryID())
		// 13th link predicate (spec §3.2 amendment): the optional
		// single-valued Session→Session delegation edge.
		link(s.ID(), "parent", s.ParentID())
	}
	// Session primaries: the deviation filter needs each session's primary
	// actor (Task 18g).
	primary := map[string]string{}
	for _, s := range sessions {
		primary[s.ID()] = s.ActorID()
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
		// 14th link predicate: activity-level attribution, rendered ONLY on
		// deviation from the session primary.
		for _, t := range a.Actors() {
			if t != primary[a.SessionID()] {
				link(a.ID(), "actors", t)
			}
		}
	}
	for _, k := range knowledge {
		link(k.ID(), "discovered_in", k.DiscoveredIn())
		for _, t := range k.About() {
			link(k.ID(), "about", t)
		}
		link(k.ID(), "supersedes", k.Supersedes())
	}
	// Exactly three Repository link predicates (Task 18e):
	// Project.repositories, Session.repository, Artifact.repository.
	for _, p := range projects {
		for _, t := range p.Repositories() {
			link(p.ID(), "repositories", t)
		}
		// 15th link predicate (spec §3.2 amendment): the Project↔Project
		// co_mention edge — derived at write time when one write mentions
		// 2+ projects (comention.go), curatable via the link whitelist.
		// Canonical direction: the smaller id is the source.
		for _, t := range p.CoMentions() {
			link(p.ID(), "co_mention", t)
		}
	}
	for _, a := range artifacts {
		link(a.ID(), "repository", a.RepositoryID())
	}
	return g
}

// GraphOptions filters FetchGraph.
type GraphOptions struct {
	Days      int    // 0 = all time
	ProjectID string // "" = all projects
	Ref       string // "" = head; else a commit id pinning the read (M2.12)
}

// FetchGraph collects the document graph as node-link JSON via a single WOQL
// pattern query with the project/days filters pushed down server-side: one
// Or-branch per document type (rdf:type + ReadDocument), the project scope
// expressed as join triples on the session→activity→discovered_in chain,
// and the days window as a Gte over a typed xsd:dateTime cutoff. One round
// trip replaces the seven Lists + client-side filtering. Single data path
// for `aglog graph` and the Desktop API; the GraphJSON contract is unchanged.
func FetchGraph(c *Client, opts GraphOptions) (GraphJSON, error) {
	cutoff := ""
	if opts.Days > 0 {
		cutoff = timeNowUTCAddDays(-opts.Days)
	}
	docs, err := c.woqlDocsAt(graphWoqlQuery(opts, cutoff), opts.Ref)
	if err != nil {
		return GraphJSON{}, err
	}
	var actors []Actor
	var projects []Project
	var sessions []Session
	var activities []Activity
	var knowledge []Knowledge
	var concepts []Concept
	var artifacts []Artifact
	var repositories []Repository
	var identityEntries []IdentityEntry
	for _, d := range docs {
		switch typeOf(d) {
		case "Actor":
			actors = append(actors, parseActor(d))
		case "Project":
			projects = append(projects, parseProject(d))
		case "Session":
			sessions = append(sessions, parseSession(d))
		case "Activity":
			activities = append(activities, parseActivity(d))
		case "Knowledge":
			knowledge = append(knowledge, parseKnowledge(d))
		case "Concept":
			concepts = append(concepts, parseConcept(d))
		case "Artifact":
			artifacts = append(artifacts, parseArtifact(d))
		case "Repository":
			repositories = append(repositories, parseRepository(d))
		case "IdentityEntry":
			identityEntries = append(identityEntries, parseIdentityEntry(d))
		}
	}
	return BuildGraph(actors, projects, sessions, activities, knowledge, concepts, artifacts,
		repositories, identityEntries), nil
}

// graphWoqlQuery builds the FetchGraph pattern query. Filter semantics are
// pushed down exactly as the client-side filter chain had them:
//   - project: sessions with project=p; activities whose session has
//     project=p; knowledge discovered in such an activity (a knowledge with
//     no discovered_in is out of scope once a project is set)
//   - days (cutoff non-empty): activities+knowledge with at >= cutoff
//     (Gte, typed xsd:dateTime); sessions, and the untyped nodes, stay
func graphWoqlQuery(opts GraphOptions, cutoff string) map[string]any {
	var sessConds, actConds, knConds []map[string]any
	if opts.ProjectID != "" {
		sessConds = append(sessConds,
			woqlTriple(woqlNodeVar("D"), woqlNodeConst("project"), woqlValueNode(opts.ProjectID)))
		actConds = append(actConds,
			woqlTriple(woqlNodeVar("D"), woqlNodeConst("session"), woqlValueVar("S")),
			woqlTriple(woqlNodeVar("S"), woqlNodeConst("project"), woqlValueNode(opts.ProjectID)))
		knConds = append(knConds,
			woqlTriple(woqlNodeVar("D"), woqlNodeConst("discovered_in"), woqlValueVar("A")),
			woqlTriple(woqlNodeVar("A"), woqlNodeConst("session"), woqlValueVar("S")),
			woqlTriple(woqlNodeVar("S"), woqlNodeConst("project"), woqlValueNode(opts.ProjectID)))
	}
	if cutoff != "" {
		actConds = append(actConds, woqlAtAfter(cutoff))
		knConds = append(knConds, woqlAtAfter(cutoff))
	}
	return woqlOr(
		woqlDocBranch("Actor"),
		woqlDocBranch("Project"),
		woqlDocBranch("Session", sessConds...),
		woqlDocBranch("Activity", actConds...),
		woqlDocBranch("Knowledge", knConds...),
		woqlDocBranch("Concept"),
		woqlDocBranch("Artifact"),
		woqlDocBranch("Repository"), // 8th branch (Task 18e)
		// 9th branch (migration 006): the actor identity handles — NOT a
		// node type, they materialize into Actor nodes. A database without
		// the class answers an empty branch (probed: the pattern simply
		// has no solutions, no error).
		woqlDocBranch("IdentityEntry"),
	)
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
