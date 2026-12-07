package internal

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildGraph(t *testing.T) {
	actors := []Actor{parseActor(map[string]any{"@id": "Actor/hermes", "name": "hermes"})}
	projects := []Project{parseProject(map[string]any{"@id": "Project/p1", "name": "p1"})}
	sessions := []Session{parseSession(map[string]any{"@id": "Session/s1", "actor": "Actor/hermes",
		"project": "Project/p1", "started_at": "2026-11-29T09:00:00Z"})}
	activities := []Activity{parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix",
		"summary": "s", "at": "2026-11-29T10:00:00Z", "session": "Session/s1",
		"mentions": []any{"Concept/c1"}})}
	concepts := []Concept{parseConcept(map[string]any{"@id": "Concept/c1", "label": "c1"})}
	g := BuildGraph(actors, projects, sessions, activities, nil, concepts, nil, nil, nil)
	if len(g.Nodes) != 5 {
		t.Fatalf("expected 5 nodes, got %d: %+v", len(g.Nodes), g.Nodes)
	}
	wantLinks := map[string]bool{
		"Session/s1|actor|Actor/hermes":   false,
		"Session/s1|project|Project/p1":   false,
		"Activity/a1|session|Session/s1":  false,
		"Activity/a1|mentions|Concept/c1": false,
	}
	for _, l := range g.Links {
		k := l.Source + "|" + l.Rel + "|" + l.Target
		if _, ok := wantLinks[k]; ok {
			wantLinks[k] = true
		}
	}
	for k, seen := range wantLinks {
		if !seen {
			t.Fatalf("missing link %s in %+v", k, g.Links)
		}
	}
	// empty graph must serialize as [] — never null (API contract, spec §3.1)
	b, err := json.Marshal(BuildGraph(nil, nil, nil, nil, nil, nil, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"nodes":[]`) || !strings.Contains(string(b), `"links":[]`) {
		t.Fatalf("empty graph JSON must be arrays, got: %s", b)
	}
}

// TestBuildGraphDiscoveredInDirection pins the discovered_in edge direction
// (spec §3.2: edge direction = triple direction — source is the subject,
// target the object; Knowledge is the subject of discovered_in).
func TestBuildGraphDiscoveredInDirection(t *testing.T) {
	knowledge := []Knowledge{parseKnowledge(map[string]any{"@id": "Knowledge/k1",
		"statement": "ElapsedRaw is seconds", "at": "2026-11-29T10:05:00Z",
		"discovered_in": "Activity/a1", "about": []any{}})}
	g := BuildGraph(nil, nil, nil, nil, knowledge, nil, nil, nil, nil)
	want := "Knowledge/k1|discovered_in|Activity/a1"
	for _, l := range g.Links {
		if l.Rel != "discovered_in" {
			continue
		}
		if got := l.Source + "|" + l.Rel + "|" + l.Target; got != want {
			t.Fatalf("discovered_in direction: got %s, want %s (source must be the subject)", got, want)
		}
		return
	}
	t.Fatalf("no discovered_in link emitted in %+v", g.Links)
}

// TestFetchGraphFiltersLive pins FetchGraph's project/days filter semantics
// against the live server — the migration police for the WOQL pushdown:
// project scope follows the session→activity→discovered_in chain, days cuts
// activities+knowledge only, and the node/link sets are exactly these.
func TestFetchGraphFiltersLive(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Graph One"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "fix", "--summary", "in graph one"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdKnow([]string{"graph one lesson", "--about", "graphone"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ := ReadState()
	if err := CmdSession([]string{"end"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Graph Two"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "fix", "--summary", "in graph two"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdKnow([]string{"graph two lesson", "--about", "graphtwo"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdSession([]string{"end"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	// backdated docs (five years old) to make the days window discriminate
	old := "2020-01-01T00:00:00Z"
	if _, err := c.Post([]map[string]any{
		{"@type": "Activity", "@id": "Activity/old", "kind": "fix", "summary": "ancient act",
			"at": old, "session": st.SessionID, "mentions": []any{}, "produced": []any{}, "related_to": []any{}},
		{"@type": "Knowledge", "@id": "Knowledge/oldk", "statement": "ancient lesson",
			"at": old, "discovered_in": "Activity/old", "about": []any{}},
	}, "tester", "backdate", false); err != nil {
		t.Fatal(err)
	}

	ids := func(g GraphJSON) map[string]bool {
		m := map[string]bool{}
		for _, n := range g.Nodes {
			m[n.ID] = true
		}
		return m
	}

	// unfiltered: everything, both projects
	g, err := FetchGraph(c, GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	all := ids(g)
	for _, id := range []string{"Project/graph-one", "Project/graph-two", "Activity/old", "Knowledge/oldk"} {
		if !all[id] {
			t.Fatalf("unfiltered graph missing %s: %v", id, all)
		}
	}

	// project filter: project-one's chain only; other types all present
	g, err = FetchGraph(c, GraphOptions{ProjectID: "Project/graph-one"})
	if err != nil {
		t.Fatal(err)
	}
	p1 := ids(g)
	if !p1["Project/graph-two"] || !p1["Actor/hermes"] {
		t.Fatalf("project filter must keep other projects/agents: %v", p1)
	}
	// the backdated docs hang off graph one's session, so they stay in
	// scope; graph two's activity+knowledge must be gone
	if !p1["Activity/old"] || !p1["Knowledge/oldk"] {
		t.Fatalf("project filter dropped graph-one chain docs: %v", p1)
	}
	oneActs, oneKs := 0, 0
	for id := range p1 {
		switch {
		case strings.HasPrefix(id, "Activity/"):
			oneActs++
		case strings.HasPrefix(id, "Knowledge/"):
			oneKs++
		}
	}
	if oneActs != 2 || oneKs != 2 {
		t.Fatalf("project graph-one must have 2 activities + 2 knowledge (fresh + backdated), got %d/%d: %v", oneActs, oneKs, p1)
	}

	// days filter: backdated activity+knowledge drop, everything else stays
	g, err = FetchGraph(c, GraphOptions{Days: 365})
	if err != nil {
		t.Fatal(err)
	}
	fresh := ids(g)
	if fresh["Activity/old"] || fresh["Knowledge/oldk"] {
		t.Fatalf("days filter must drop backdated docs: %v", fresh)
	}
	if !fresh["Project/graph-one"] || !fresh["Actor/hermes"] {
		t.Fatalf("days filter must keep projects/agents/sessions: %v", fresh)
	}

	// both filters at once
	g, err = FetchGraph(c, GraphOptions{ProjectID: "Project/graph-two", Days: 365})
	if err != nil {
		t.Fatal(err)
	}
	both := ids(g)
	if both["Activity/old"] || !both["Project/graph-one"] {
		t.Fatalf("combined filters wrong: %v", both)
	}
	twoKs := 0
	for id := range both {
		if strings.HasPrefix(id, "Knowledge/") {
			twoKs++
		}
	}
	if twoKs != 1 {
		t.Fatalf("project graph-two must have exactly 1 knowledge, got %d: %v", twoKs, both)
	}
}

// TestBuildGraphParentLink pins the 13th link predicate (spec §3.2
// amendment): Session.parent — the optional single-valued Session→Session
// delegation edge. Source = the child session, target = the parent (triple
// direction); an absent parent emits no link.
func TestBuildGraphParentLink(t *testing.T) {
	sessions := []Session{
		parseSession(map[string]any{"@id": "Session/s0", "actor": "Actor/hermes",
			"project": "Project/p1", "started_at": "2026-12-01T09:00:00Z"}),
		parseSession(map[string]any{"@id": "Session/s1", "actor": "Actor/hermes",
			"project": "Project/p1", "started_at": "2026-12-01T10:00:00Z", "parent": "Session/s0"}),
	}
	g := BuildGraph(nil, nil, sessions, nil, nil, nil, nil, nil, nil)
	want := "Session/s1|parent|Session/s0"
	seen := false
	for _, l := range g.Links {
		k := l.Source + "|" + l.Rel + "|" + l.Target
		if l.Rel == "parent" && k != want {
			t.Fatalf("unexpected parent link %q in %+v", k, g.Links)
		}
		if k == want {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("parent link %q missing in %+v", want, g.Links)
	}
	// an unset parent must not emit an empty-target link
	for _, l := range g.Links {
		if l.Target == "" || l.Source == "" {
			t.Fatalf("link with empty endpoint leaked: %+v", l)
		}
	}
}

// TestFetchGraphParentLinkLive is the parent-rel live parity gate (spec §3.2
// amendment): a session seeded with --parent-session must render from the
// real server as {source: <child>, target: <parent>, rel: "parent"} — the
// parent rides in the session branch's ReadDocument, so only the link
// builder decides — and no rel outside the 13-rel normative set may leak.
func TestFetchGraphParentLinkLive(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Parent Graph"}); err != nil {
		t.Fatal(err)
	}
	parent, _, _ := ReadState()
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Parent Graph",
		"--parent-session", parent.SessionID}); err != nil {
		t.Fatal(err)
	}
	child, _, _ := ReadState()
	c := NewClient(LoadConfig())
	g, err := FetchGraph(c, GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := child.SessionID + "|parent|" + parent.SessionID
	allowedRels := map[string]bool{
		"actor": true, "project": true, "session": true, "part_of": true,
		"mentions": true, "produced": true, "related_to": true,
		"discovered_in": true, "about": true, "supersedes": true,
		"repositories": true, "repository": true, "parent": true, // 13 rels (§3.2)
	}
	seen := false
	for _, l := range g.Links {
		if !allowedRels[l.Rel] {
			t.Fatalf("leaked link rel %q: %+v", l.Rel, l)
		}
		if l.Source+"|"+l.Rel+"|"+l.Target == want {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("seeded parent edge must render as %q, links: %+v", want, g.Links)
	}
}

// TestBuildGraphRepository pins the Repository node mapping (kind
// "Repository", label = name) and EXACTLY three new link predicates —
// Project.repositories, Session.repository, Artifact.repository (Task 18e).
// No other new rel may leak into the payload.
func TestBuildGraphRepository(t *testing.T) {
	projects := []Project{parseProject(map[string]any{"@id": "Project/p1", "name": "p1",
		"repositories": []any{"Repository/aglog"}})}
	sessions := []Session{parseSession(map[string]any{"@id": "Session/s1", "actor": "Actor/hermes",
		"project": "Project/p1", "started_at": "2026-12-01T09:00:00Z", "repository": "Repository/aglog"})}
	artifacts := []Artifact{parseArtifact(map[string]any{"@id": "Artifact/a1",
		"path": "64a61b1", "at": "2026-12-01T10:00:00Z", "repository": "Repository/aglog"})}
	repositories := []Repository{parseRepository(map[string]any{"@id": "Repository/aglog",
		"name": "aglog", "remote": "https://example.com/aglog.git"})}
	g := BuildGraph(nil, projects, sessions, nil, nil, nil, artifacts, repositories, nil)

	var repoNode *Node
	for i, n := range g.Nodes {
		if n.ID == "Repository/aglog" {
			repoNode = &g.Nodes[i]
		}
	}
	if repoNode == nil {
		t.Fatalf("Repository node missing: %+v", g.Nodes)
	}
	if repoNode.Type != "Repository" || repoNode.Label != "aglog" {
		t.Fatalf("repo node must be kind Repository with label = name, got %+v", repoNode)
	}

	want := map[string]bool{
		"Project/p1|repositories|Repository/aglog": false,
		"Session/s1|repository|Repository/aglog":   false,
		"Artifact/a1|repository|Repository/aglog":  false,
	}
	allowedRels := map[string]bool{
		"actor": true, "project": true, "session": true, "part_of": true,
		"mentions": true, "produced": true, "related_to": true,
		"discovered_in": true, "about": true, "supersedes": true,
		"repositories": true, "repository": true,
		"parent": true, // 13th rel (spec §3.2 amendment): Session→Session delegation
	}
	for _, l := range g.Links {
		if !allowedRels[l.Rel] {
			t.Fatalf("leaked link rel %q: %+v", l.Rel, l)
		}
		k := l.Source + "|" + l.Rel + "|" + l.Target
		if _, ok := want[k]; ok {
			want[k] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Fatalf("missing repo link %s in %+v", k, g.Links)
		}
	}
}

// TestGraphWoqlQueryAST pins the pushed-down filters in the generated WOQL
// AST: one Or over per-type branches (rdf:type + ReadDocument), project
// scope as join triples on the session→activity→discovered_in chain, days
// as a Gte over a typed xsd:dateTime literal.
func TestGraphWoqlQueryAST(t *testing.T) {
	// no filters: 9 plain branches (7 document types + Repository, Task 18e,
	// + IdentityEntry, migration 006 — the handle entries materialize into
	// Actor nodes, never graph nodes)
	q := graphWoqlQuery(GraphOptions{}, "")
	ors := q["or"].([]map[string]any)
	if len(ors) != 9 {
		t.Fatalf("expected 9 type branches, got %d", len(ors))
	}
	first := ors[0]["and"].([]map[string]any)
	if first[0]["@type"] != "Triple" || first[len(first)-1]["@type"] != "ReadDocument" {
		t.Fatalf("branch must be isa-triple + conds + ReadDocument: %v", first)
	}
	class := first[0]["object"].(map[string]any)["node"]
	if class != "@schema:Actor" {
		t.Fatalf("first branch must be Agent, got %v", class)
	}
	// 8th branch: Repository — isa-triple + ReadDocument, no filters
	last := ors[7]["and"].([]map[string]any)
	if last[0]["object"].(map[string]any)["node"] != "@schema:Repository" ||
		last[len(last)-1]["@type"] != "ReadDocument" || len(last) != 2 {
		t.Fatalf("8th branch must be plain Repository (isa + read): %v", last)
	}
	// 9th branch: IdentityEntry — plain (isa + read), the migration 006
	// handle entries; BuildGraph materializes them into Actor nodes
	ninth := ors[8]["and"].([]map[string]any)
	if ninth[0]["object"].(map[string]any)["node"] != "@schema:IdentityEntry" ||
		ninth[len(ninth)-1]["@type"] != "ReadDocument" || len(ninth) != 2 {
		t.Fatalf("9th branch must be plain IdentityEntry (isa + read): %v", ninth)
	}

	// project filter: session branch pins project, activity/knowledge chain through S/A
	q = graphWoqlQuery(GraphOptions{ProjectID: "Project/p1"}, "")
	ors = q["or"].([]map[string]any)
	if len(ors) != 9 {
		t.Fatalf("expected 9 type branches, got %d", len(ors))
	}
	branchConds := func(i int) []map[string]any {
		return ors[i]["and"].([]map[string]any)
	}
	// branch order: Agent(0) Project(1) Session(2) Activity(3) Knowledge(4) Concept(5) Artifact(6)
	// Repository(7) IdentityEntry(8)
	// sessions branch: Triple(D, project, "Project/p1")
	sess := branchConds(2)
	proj := sess[1]["object"].(map[string]any)
	if proj["node"] != "Project/p1" {
		t.Fatalf("session branch not project-pinned: %v", sess)
	}
	// activities branch: session join + project on S
	acts := branchConds(3)
	if len(acts) != 4 { // isa, session-join, project-on-S, read
		t.Fatalf("activity branch conds: %v", acts)
	}
	if acts[1]["object"].(map[string]any)["variable"] != "S" {
		t.Fatalf("activity branch must join via session var S: %v", acts)
	}
	if acts[2]["subject"].(map[string]any)["variable"] != "S" ||
		acts[2]["object"].(map[string]any)["node"] != "Project/p1" {
		t.Fatalf("activity branch must pin S's project: %v", acts)
	}
	// knowledge branch: discovered_in → A, A.session → S, S.project → p1
	kn := branchConds(4)
	if len(kn) != 5 {
		t.Fatalf("knowledge branch conds: %v", kn)
	}
	if kn[1]["object"].(map[string]any)["variable"] != "A" ||
		kn[2]["subject"].(map[string]any)["variable"] != "A" ||
		kn[3]["object"].(map[string]any)["node"] != "Project/p1" {
		t.Fatalf("knowledge branch chain wrong: %v", kn)
	}

	// days filter: Gte with a typed dateTime literal on activity+knowledge branches
	q = graphWoqlQuery(GraphOptions{}, "2026-11-24T12:00:00Z")
	ors = q["or"].([]map[string]any)
	for _, i := range []int{3, 4} {
		conds := ors[i]["and"].([]map[string]any)
		gte := conds[1]["and"].([]map[string]any)[1]
		if gte["@type"] != "Gte" {
			t.Fatalf("days filter must be Gte: %v", gte)
		}
		lit := gte["right"].(map[string]any)["data"].(map[string]any)
		if lit["@type"] != "xsd:dateTime" || lit["@value"] != "2026-11-24T12:00:00Z" {
			t.Fatalf("cutoff literal must be typed xsd:dateTime: %v", lit)
		}
	}
	// unfiltered branches must NOT carry a days condition
	q = graphWoqlQuery(GraphOptions{}, "2026-11-24T12:00:00Z")
	ors = q["or"].([]map[string]any)
	for _, i := range []int{0, 1, 2, 5, 6, 7, 8} {
		if conds := ors[i]["and"].([]map[string]any); len(conds) != 2 {
			t.Fatalf("branch %d must stay unfiltered: %v", i, conds)
		}
	}
}

// TestFetchGraphRepositoryLive is the Task 18e live parity gate: a seeded
// repo + the three edge kinds must come back from the real server as a
// Repository node with the right label, all three link kinds present, and
// no node/link kinds leaked beyond the 8-kind contract.
func TestFetchGraphRepositoryLive(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Repo Graph",
		"--repo", "aglog", "--repo-remote", "https://example.com/aglog.git",
		"--repo-path", "/Volumes/Development/hermes-rw/aglog"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "implement", "--summary", "commit abc1234 (aglog)",
		"--artifacts", "abc1234", "--repo", "aglog"}); err != nil {
		t.Fatal(err)
	}
	// Project.repositories is not CLI-settable (many-to-many; curated by
	// link/review passes) — seed it directly for the parity gate.
	c := NewClient(LoadConfig())
	proj, found, err := c.GetOne("Project/repo-graph")
	if err != nil || !found {
		t.Fatalf("project missing: found=%v err=%v", found, err)
	}
	proj["repositories"] = []any{"Repository/aglog"}
	if err := c.Replace(proj, "tester", "seed project.repositories"); err != nil {
		t.Fatal(err)
	}

	g, err := FetchGraph(c, GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	var repoNode *Node
	for i, n := range g.Nodes {
		kinds[n.Type] = true
		if n.ID == "Repository/aglog" {
			repoNode = &g.Nodes[i]
		}
	}
	if repoNode == nil {
		t.Fatalf("Repository node missing from live graph: %+v", g.Nodes)
	}
	if repoNode.Type != "Repository" || repoNode.Label != "aglog" {
		t.Fatalf("repo node must be kind Repository, label = name, got %+v", repoNode)
	}
	wantKinds := map[string]bool{"Actor": true, "Project": true, "Session": true,
		"Activity": true, "Artifact": true, "Repository": true}
	for k := range kinds {
		if !wantKinds[k] {
			t.Fatalf("leaked node kind %q (allowed: 8 kinds, no Knowledge/AglogQuery here)", k)
		}
	}
	for k := range wantKinds {
		if !kinds[k] {
			t.Fatalf("missing node kind %q: %v", k, kinds)
		}
	}

	wantLinks := map[string]bool{
		"Project/repo-graph|repositories|Repository/aglog": false,
	}
	st, _, _ := ReadState()
	sessRepo := st.SessionID + "|repository|Repository/aglog"
	artRepo := ArtifactID("abc1234") + "|repository|Repository/aglog"
	seenSess, seenArt := false, false
	for _, l := range g.Links {
		k := l.Source + "|" + l.Rel + "|" + l.Target
		if k == sessRepo {
			seenSess = true
		}
		if k == artRepo {
			seenArt = true
		}
		if _, ok := wantLinks[k]; ok {
			wantLinks[k] = true
		}
	}
	for k, seen := range wantLinks {
		if !seen {
			t.Fatalf("missing link %s in %+v", k, g.Links)
		}
	}
	if !seenSess {
		t.Fatalf("session.repository link missing (%s) in %+v", sessRepo, g.Links)
	}
	if !seenArt {
		t.Fatalf("artifact.repository link missing (%s) in %+v", artRepo, g.Links)
	}
}

// TestWorkstreamWoqlQueryAST pins the workstream traversal AST: 3 branches
// (sessions of project; activities via session; knowledge via discovered_in
// + session), days pushed onto activity+knowledge only.
func TestWorkstreamWoqlQueryAST(t *testing.T) {
	q := workstreamWoqlQuery("Project/p1", "")
	ors := q["or"].([]map[string]any)
	if len(ors) != 3 {
		t.Fatalf("expected 3 branches, got %d", len(ors))
	}
	sess := ors[0]["and"].([]map[string]any)
	if sess[1]["object"].(map[string]any)["node"] != "Project/p1" {
		t.Fatalf("session branch not project-pinned: %v", sess)
	}
	acts := ors[1]["and"].([]map[string]any)
	if acts[1]["object"].(map[string]any)["variable"] != "S" ||
		acts[2]["object"].(map[string]any)["node"] != "Project/p1" {
		t.Fatalf("activity branch must join session→project: %v", acts)
	}
	kn := ors[2]["and"].([]map[string]any)
	if kn[1]["object"].(map[string]any)["variable"] != "A" ||
		kn[2]["object"].(map[string]any)["variable"] != "S" ||
		kn[3]["object"].(map[string]any)["node"] != "Project/p1" {
		t.Fatalf("knowledge branch chain wrong: %v", kn)
	}
	// days: activity+knowledge get the Gte condition, sessions stay unfiltered
	q = workstreamWoqlQuery("Project/p1", "2026-11-24T12:00:00Z")
	ors = q["or"].([]map[string]any)
	if conds := ors[0]["and"].([]map[string]any); len(conds) != 3 {
		t.Fatalf("session branch must not carry a days filter: %v", conds)
	}
	for _, i := range []int{1, 2} {
		conds := ors[i]["and"].([]map[string]any)
		gte := conds[len(conds)-2]["and"].([]map[string]any)[1]
		if gte["@type"] != "Gte" {
			t.Fatalf("branch %d missing days filter: %v", i, conds)
		}
	}
}

// TestCollectWorkstreamSortsLive pins the documented /timeline sorts
// (sessions by started_at asc, activities+knowledge by at asc) against the
// live server, with deliberately out-of-order documents.
func TestCollectWorkstreamSortsLive(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Sort Pin"}); err != nil {
		t.Fatal(err)
	}
	st, _, _ := ReadState()
	if err := CmdSession([]string{"end"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	// insert out of chronological order: late session first, early second
	if _, err := c.Post([]map[string]any{
		{"@type": "Session", "@id": "Session/late", "actor": "Actor/hermes",
			"project": "Project/sort-pin", "started_at": "2026-06-02T09:00:00Z", "summary": "late"},
		{"@type": "Session", "@id": "Session/early", "actor": "Actor/hermes",
			"project": "Project/sort-pin", "started_at": "2026-06-01T09:00:00Z", "summary": "early"},
		{"@type": "Activity", "@id": "Activity/late-act", "kind": "fix", "summary": "late act",
			"at": "2026-06-02T10:00:00Z", "session": "Session/late", "mentions": []any{}, "produced": []any{}, "related_to": []any{}},
		{"@type": "Activity", "@id": "Activity/early-act", "kind": "fix", "summary": "early act",
			"at": "2026-06-01T10:00:00Z", "session": "Session/early", "mentions": []any{}, "produced": []any{}, "related_to": []any{}},
		{"@type": "Knowledge", "@id": "Knowledge/late-k", "statement": "late lesson",
			"at": "2026-06-02T11:00:00Z", "discovered_in": "Activity/late-act", "about": []any{}},
		{"@type": "Knowledge", "@id": "Knowledge/early-k", "statement": "early lesson",
			"at": "2026-06-01T11:00:00Z", "discovered_in": "Activity/early-act", "about": []any{}},
	}, "tester", "sort pin", false); err != nil {
		t.Fatal(err)
	}
	d, err := CollectWorkstream(c, "Project/sort-pin", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Sessions) != 3 || d.Sessions[0].ID() != "Session/early" || d.Sessions[1].ID() != "Session/late" {
		t.Fatalf("sessions not started_at asc: %+v", d.Sessions)
	}
	if len(d.Activities) != 2 || d.Activities[0].ID() != "Activity/early-act" {
		t.Fatalf("activities not at asc: %+v", d.Activities)
	}
	if len(d.Knowledge) != 2 || d.Knowledge[0].ID() != "Knowledge/early-k" {
		t.Fatalf("knowledge not at asc: %+v", d.Knowledge)
	}
	_ = st
}
