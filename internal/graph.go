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
	// Kind (migration 007) is the Artifact's namespaced type
	// discriminator (aws:ec2:instance, ...), projected only for
	// Artifact nodes that carry one. omitempty keeps every other
	// node shape byte-identical.
	Kind string `json:"kind,omitempty"`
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
		// Label (migration 007): the human display name when set, else
		// the locator — both truncated to the graph's node-label bound.
		label := art.Label()
		if label == "" {
			label = art.Locator()
		}
		g.Nodes = append(g.Nodes, Node{
			ID: art.ID(), Type: art.Type(), Label: truncate(label, 44), Kind: art.Kind(),
		})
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
		// references (migration 007): the external-object artifacts this
		// activity is about — the 17th link predicate.
		for _, t := range a.References() {
			link(a.ID(), "references", t)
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
		// references (migration 007): the external-object artifacts this
		// knowledge is about.
		for _, t := range k.References() {
			link(k.ID(), "references", t)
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
		// Object-graph edges (migration 007): references is a Set;
		// part_of is the single containment edge.
		for _, t := range a.References() {
			link(a.ID(), "references", t)
		}
		link(a.ID(), "part_of", a.PartOf())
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
//
// The untyped branches (Concept, Artifact, Repository, Actor,
// IdentityEntry) are NOT unconditional under a project scope — that was the
// leak: every project graph carried the whole database's untyped nodes.
// They are scoped to the project's own linked subgraph:
//   - Concept: an in-scope Activity mentions it OR in-scope Knowledge is
//     about it
//   - Artifact: the same linked-to-in-scope rule (produced/mentions/about)
//   - Repository: the scoped project's repositories rel and/or an in-scope
//     artifact's repository rel
//   - Actor: in-scope sessions' actor rel plus their operated_by owners (so
//     no operated_by link dangles)
//   - IdentityEntry: identities of those in-scope actors (Actor.identities)
//   - Project: only the scoped project
//
// The scope subqueries reuse the project scope of the typed branches. The
// days window stays exactly where it was — on the Activity/Knowledge
// branches only (spec: days limits Activity/Knowledge nodes) — so untyped
// nodes are not windowed. All Projects (ProjectID == "") leaves every
// branch unconditional, unchanged.
func graphWoqlQuery(opts GraphOptions, cutoff string) map[string]any {
	var sessConds, actConds, knConds []map[string]any
	var actorConds, projectConds, conceptConds, artifactConds, repoConds, identityConds []map[string]any
	if opts.ProjectID != "" {
		p := opts.ProjectID
		sessConds = append(sessConds,
			woqlTriple(woqlNodeVar("D"), woqlNodeConst("project"), woqlValueNode(p)))
		actConds = append(actConds,
			woqlTriple(woqlNodeVar("D"), woqlNodeConst("session"), woqlValueVar("S")),
			woqlTriple(woqlNodeVar("S"), woqlNodeConst("project"), woqlValueNode(p)))
		knConds = append(knConds,
			woqlTriple(woqlNodeVar("D"), woqlNodeConst("discovered_in"), woqlValueVar("A")),
			woqlTriple(woqlNodeVar("A"), woqlNodeConst("session"), woqlValueVar("S")),
			woqlTriple(woqlNodeVar("S"), woqlNodeConst("project"), woqlValueNode(p)))

		// Project: only the scoped project node.
		projectConds = append(projectConds,
			woqlEquals(woqlNodeVar("D"), woqlNodeConst(p)))

		// Concept: linked from an in-scope Activity (mentions) or
		// in-scope Knowledge (about).
		conceptConds = append(conceptConds, woqlOr(
			graphScopeAnd(
				woqlTriple(woqlNodeVar("CMA"), woqlNodeConst("mentions"), woqlValueVar("D")),
				graphScopeActivity("CMA", "CMS", p)),
			graphScopeAnd(
				woqlTriple(woqlNodeVar("CK"), woqlNodeConst("about"), woqlValueVar("D")),
				graphScopeKnowledge("CK", "CKA", "CKS", p)),
		))

		// Artifact: the linked-to-in-scope rule PLUS the external-object
		// graph closure (migration 007). Direct seeds are produced/mentions/
		// about (the pre-007 rule), Activity.references, and
		// Knowledge.references from in-scope activities/knowledge. From
		// those seed artifacts, WOQL PathPlus(references|part_of) pulls the
		// transitive object closure (instance -> AMI/role/account, role ->
		// policy), so a referenced object arrives with its dependency
		// subgraph while the other project's objects stay excluded.
		artifactConds = append(artifactConds, graphArtifactScope("D", p))

		// Repository: the scoped project's repositories rel, plus the
		// repository of any in-scope artifact (direct references and the
		// migration-007 object closure — so no artifact→repository link
		// dangles).
		repoConds = append(repoConds, woqlOr(
			woqlTriple(woqlNodeConst(p), woqlNodeConst("repositories"), woqlValueVar("D")),
			woqlAnd(
				woqlTriple(woqlNodeVar("RA"), woqlNodeConst("repository"), woqlValueVar("D")),
				graphArtifactScope("RA", p),
			),
		))

		// Actor: in-scope sessions' actor rel plus their operated_by owners.
		actorConds = append(actorConds, woqlOr(
			woqlAnd(
				woqlTriple(woqlNodeVar("SA"), woqlNodeConst("actor"), woqlValueVar("D")),
				woqlTriple(woqlNodeVar("SA"), woqlNodeConst("project"), woqlValueNode(p)),
			),
			woqlAnd(
				woqlTriple(woqlNodeVar("SO"), woqlNodeConst("actor"), woqlValueVar("SOA")),
				woqlTriple(woqlNodeVar("SO"), woqlNodeConst("project"), woqlValueNode(p)),
				woqlTriple(woqlNodeVar("SOA"), woqlNodeConst("operated_by"), woqlValueVar("D")),
			),
		))

		// IdentityEntry: identities of the in-scope actors (session actors
		// plus operated_by owners) via the Actor.identities relation.
		identityConds = append(identityConds, woqlOr(
			woqlAnd(
				woqlTriple(woqlNodeVar("IS"), woqlNodeConst("actor"), woqlValueVar("IA")),
				woqlTriple(woqlNodeVar("IS"), woqlNodeConst("project"), woqlValueNode(p)),
				woqlTriple(woqlNodeVar("IA"), woqlNodeConst("identities"), woqlValueVar("D")),
			),
			woqlAnd(
				woqlTriple(woqlNodeVar("IO"), woqlNodeConst("actor"), woqlValueVar("IOA")),
				woqlTriple(woqlNodeVar("IO"), woqlNodeConst("project"), woqlValueNode(p)),
				woqlTriple(woqlNodeVar("IOA"), woqlNodeConst("operated_by"), woqlValueVar("IOW")),
				woqlTriple(woqlNodeVar("IOW"), woqlNodeConst("identities"), woqlValueVar("D")),
			),
		))
	}
	if cutoff != "" {
		actConds = append(actConds, woqlAtAfter(cutoff))
		knConds = append(knConds, woqlAtAfter(cutoff))
	}
	return woqlOr(
		woqlDocBranch("Actor", actorConds...),
		woqlDocBranch("Project", projectConds...),
		woqlDocBranch("Session", sessConds...),
		woqlDocBranch("Activity", actConds...),
		woqlDocBranch("Knowledge", knConds...),
		woqlDocBranch("Concept", conceptConds...),
		woqlDocBranch("Artifact", artifactConds...),
		woqlDocBranch("Repository", repoConds...),
		// IdentityEntry (migration 006): the actor identity handles — NOT a
		// node type, they materialize into Actor nodes. A database without
		// the class answers an empty branch (probed: the pattern simply
		// has no solutions, no error).
		woqlDocBranch("IdentityEntry", identityConds...),
	)
}

// graphScopeActivity binds actVar to an activity in the project's scope —
// its session has project=p. sessVar is the session join variable; every
// variable name must be unique within the enclosing conjunction (WOQL
// variables join). The days window is deliberately NOT applied here: it
// limits Activity/Knowledge nodes only (spec), never the untyped nodes
// scoped through them.
func graphScopeActivity(actVar, sessVar, projectID string) []map[string]any {
	return []map[string]any{
		woqlTriple(woqlNodeVar(actVar), woqlNodeConst("session"), woqlValueVar(sessVar)),
		woqlTriple(woqlNodeVar(sessVar), woqlNodeConst("project"), woqlValueNode(projectID)),
	}
}

// graphScopeKnowledge binds knVar to knowledge in the project's scope —
// discovered_in an activity of the project (a knowledge with no
// discovered_in is out of scope). actVar/sessVar are the join variables.
// Like graphScopeActivity it carries no days condition (spec: days limits
// Activity/Knowledge nodes only).
func graphScopeKnowledge(knVar, actVar, sessVar, projectID string) []map[string]any {
	return []map[string]any{
		woqlTriple(woqlNodeVar(knVar), woqlNodeConst("discovered_in"), woqlValueVar(actVar)),
		woqlTriple(woqlNodeVar(actVar), woqlNodeConst("session"), woqlValueVar(sessVar)),
		woqlTriple(woqlNodeVar(sessVar), woqlNodeConst("project"), woqlValueNode(projectID)),
	}
}

// graphScopeAnd prepends the link triple (the untyped node D/RA is its
// object) to an in-scope activity/knowledge condition list and returns the
// conjunction — the "linked from an in-scope node" shape.
func graphScopeAnd(link map[string]any, scope []map[string]any) map[string]any {
	return woqlAnd(append([]map[string]any{link}, scope...)...)
}

// graphArtifactDirect binds the artifact variable v to an artifact directly
// linked into the project's scope: produced/mentions/about (the pre-007
// linked-to-in-scope rule) plus Activity.references and
// Knowledge.references from in-scope activities/knowledge. The variable
// prefix v keeps every join variable distinct per invocation (WOQL
// variables join globally within a conjunction).
func graphArtifactDirect(v, projectID string) map[string]any {
	return woqlOr(
		graphScopeAnd(
			woqlTriple(woqlNodeVar(v+"PA"), woqlNodeConst("produced"), woqlValueVar(v)),
			graphScopeActivity(v+"PA", v+"PS", projectID)),
		graphScopeAnd(
			woqlTriple(woqlNodeVar(v+"MA"), woqlNodeConst("mentions"), woqlValueVar(v)),
			graphScopeActivity(v+"MA", v+"MS", projectID)),
		graphScopeAnd(
			woqlTriple(woqlNodeVar(v+"KA"), woqlNodeConst("about"), woqlValueVar(v)),
			graphScopeKnowledge(v+"KA", v+"KAA", v+"KAS", projectID)),
		graphScopeAnd(
			woqlTriple(woqlNodeVar(v+"XA"), woqlNodeConst("references"), woqlValueVar(v)),
			graphScopeActivity(v+"XA", v+"XS", projectID)),
		graphScopeAnd(
			woqlTriple(woqlNodeVar(v+"KRA"), woqlNodeConst("references"), woqlValueVar(v)),
			graphScopeKnowledge(v+"KRA", v+"KRAA", v+"KRAS", projectID)),
	)
}

// graphArtifactScope is the complete project-scoped artifact condition:
// the direct in-scope artifacts plus the transitive object closure over
// references|part_of (migration 007). The closure starts from a directly
// in-scope seed artifact (a distinct variable, v+"OS") and walks one or more
// edges — PathPlus — so a referenced EC2 instance pulls its AMI, role and
// account, and the role's policy. Path is cycle-safe; the closure is
// unbounded (no artificial hop limit). It is a REACHABILITY rule, not an
// ownership rule: an object linked into two projects appears in both, while
// an unlinked object in another project stays excluded.
func graphArtifactScope(v, projectID string) map[string]any {
	seed := v + "OS"
	return woqlOr(
		graphArtifactDirect(v, projectID),
		woqlAnd(
			graphArtifactDirect(seed, projectID),
			woqlPath(
				woqlValueVar(seed),
				woqlPathPlus(woqlPathOr(
					woqlPathPredicate("references"),
					woqlPathPredicate("part_of"),
				)),
				woqlValueVar(v),
			),
		),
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
