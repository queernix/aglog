package internal

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP stdio server (plan Task 19b): typed tools over the domain core.
// The layering rule applies — this file is a TRANSPORT layer: JSON in,
// validation that mirrors the CLI's reconciled rules, calls to the same
// domain functions the CLI uses (contextDocs, Ensure*, ReadState,
// WriteState, c.Post/c.Replace), JSON out. No business logic lives here;
// every rule enforced below cites its CLI twin.

// Named string types carry the vocabularies as real JSON-Schema enums.
// jsonschema-go infers a named string as plain "string" (infer.go), so each
// enum type is registered with an explicit schema at construction — the
// SDK validates tool inputs against it, rejecting invalid values as tool
// errors before the handler runs (server.go toolForErr → applySchema).
type (
	mcpLogKind       string // activityKinds (log.go)
	mcpOutcome       string // activityOutcomes (log.go)
	mcpActorType     string // actorTypes (migrate.go)
	mcpSessionAction string // start|end (session.go CmdSession)
)

// --- aglog_query -----------------------------------------------------------

type mcpQueryIn struct {
	Query string `json:"query" jsonschema:"search terms (hybrid vector + term search)"`
	Count int    `json:"count,omitempty" jsonschema:"max hits per kind (default 10)"`
}

// mcpHit is one structured search hit, mirroring what the context path
// returns: a Knowledge or Activity document with its id, text, timestamp
// and (knowledge only) the labels of its about concepts.
type mcpHit struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`                // "Knowledge" | "Activity"
	Kind      string   `json:"kind,omitempty"`      // Activity kind
	Statement string   `json:"statement,omitempty"` // Knowledge statement
	Summary   string   `json:"summary,omitempty"`   // Activity summary
	At        string   `json:"at"`
	About     []string `json:"about,omitempty"` // concept labels (Knowledge)
}

type mcpQueryOut struct {
	Hits []mcpHit `json:"hits"`
}

// mcpQueryTool answers a query via the context seam (context.go
// contextDocs): hybrid /api/search with the term fallback, then the
// ContextReport ranking — term score first, search distance as the
// tiebreak on the search path, recency last, with the search-membership
// floor so a semantic-only hit is never silently dropped. The comparator
// and the per-kind cap duplicate ContextReport's (context.go) because
// that function renders text; the semantics are pinned by the shared
// tests.
func mcpQueryTool(_ context.Context, _ *mcp.CallToolRequest, in mcpQueryIn) (*mcp.CallToolResult, mcpQueryOut, error) {
	if strings.TrimSpace(in.Query) == "" {
		return nil, mcpQueryOut{}, errors.New(`query must not be empty (usage: aglog_query {"query": "search terms"})`)
	}
	limit := in.Count
	if limit <= 0 {
		limit = 10 // ContextReport's default (context.go)
	}
	c := NewClient(LoadConfig())
	knowledge, activities, concepts, searchDist, err := contextDocs(c, in.Query, limit)
	if err != nil {
		return nil, mcpQueryOut{}, err
	}
	labels := map[string]string{}
	for _, con := range concepts {
		labels[con.ID()] = con.Label()
	}
	aboutLabels := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			if l := labels[id]; l != "" {
				out = append(out, l)
			}
		}
		return out
	}
	terms := strings.Fields(strings.ToLower(in.Query))

	type ranked struct {
		hit   mcpHit
		score int
		dist  float64
		key   string
	}
	rank := func(in []ranked) { // ContextReport's comparator, verbatim semantics
		sort.Slice(in, func(i, j int) bool {
			if in[i].score != in[j].score {
				return in[i].score > in[j].score
			}
			if searchDist != nil && in[i].dist != in[j].dist {
				return in[i].dist < in[j].dist
			}
			return in[i].key > in[j].key
		})
	}
	cap := func(in []ranked) []mcpHit {
		var out []mcpHit
		for i, e := range in {
			if i >= limit {
				break
			}
			out = append(out, e.hit)
		}
		return out
	}

	var ks, as []ranked
	for _, k := range knowledge {
		lbl := strings.Join(aboutLabels(k.About()), ", ")
		score := ScoreText(k.Statement()+" "+k.Detail(), terms) + ScoreText(lbl, terms)
		dist, hit := searchDist[k.ID()]
		if score == 0 && !hit {
			continue // term path drops score-0 (context.go)
		}
		ks = append(ks, ranked{mcpHit{
			ID: k.ID(), Type: "Knowledge", Statement: k.Statement(), At: k.At(),
			About: aboutLabels(k.About()),
		}, score, dist, k.At()})
	}
	for _, a := range activities {
		score := ScoreText(a.Summary()+" "+a.Detail(), terms)
		dist, hit := searchDist[a.ID()]
		if score == 0 && !hit {
			continue // term path drops score-0 (context.go)
		}
		as = append(as, ranked{mcpHit{
			ID: a.ID(), Type: "Activity", Kind: a.Kind(), Summary: a.Summary(), At: a.At(),
		}, score, dist, a.At()})
	}
	rank(ks)
	rank(as)

	// Knowledge first, then Activities — the report's section order
	// (context.go); always a non-nil array so the structured output is
	// `[]`, never `null` (the SDK validates output schemas).
	hits := append([]mcpHit{}, cap(ks)...)
	hits = append(hits, cap(as)...)
	return nil, mcpQueryOut{Hits: hits}, nil
}

// --- aglog_log -------------------------------------------------------------

type mcpLogIn struct {
	Kind      mcpLogKind `json:"kind" jsonschema:"decide|document|fix|implement|investigate|verify"`
	Summary   string     `json:"summary" jsonschema:"one-line summary"`
	Detail    string     `json:"detail,omitempty" jsonschema:"detail payload (inline text)"`
	Mentions  []string   `json:"mentions,omitempty" jsonschema:"concept labels to mention"`
	Artifacts []string   `json:"artifacts,omitempty" jsonschema:"produced file paths"`
	Outcome   mcpOutcome `json:"outcome,omitempty" jsonschema:"ok|failed|blocked — structured result of this activity"`
	Commit    string     `json:"commit,omitempty" jsonschema:"commit hash — pins the repo state as one artifact"`
	Repo      string     `json:"repo,omitempty" jsonschema:"repository slug — attaches Artifact.repository to every artifact of this entry"`
	// Actors (Task 18g): activity-level attribution, mirroring the CLI's
	// repeatable --actor flag — each entry is "name" (pre-existing actor)
	// or "name:type" (may create a new actor with explicit provenance).
	// Absent resolves to [session.actor] at write time.
	Actors []string `json:"actors,omitempty" jsonschema:"actor attribution entries: name or name:type (type: agent|human|automation)"`
}

type mcpLogOut struct {
	ID string `json:"id"`
}

// mcpLogTool records one Activity in the active session — CmdLog (log.go)
// without the flag/stdin plumbing: same vocabularies, same reconciled
// rules (repo requires artifacts-or-commit; commit is exclusive with
// artifacts), same state-file binding, same document shape.
func mcpLogTool(_ context.Context, _ *mcp.CallToolRequest, in mcpLogIn) (*mcp.CallToolResult, mcpLogOut, error) {
	kind := string(in.Kind)
	if !slices.Contains(activityKinds, kind) {
		return nil, mcpLogOut{}, fmt.Errorf("unknown kind %q (allowed: %s)", kind, strings.Join(activityKinds, ", "))
	}
	if in.Summary == "" {
		return nil, mcpLogOut{}, errors.New("log requires kind and summary")
	}
	outcome := string(in.Outcome)
	if outcome != "" && !slices.Contains(activityOutcomes, outcome) {
		return nil, mcpLogOut{}, fmt.Errorf("unknown outcome %q (allowed: %s)", outcome, strings.Join(activityOutcomes, ", "))
	}
	// The CLI's reconciled rules (log.go, Tasks 18e/18f), checked before
	// any write so no partial state is recorded.
	if in.Repo != "" && len(in.Artifacts) == 0 && in.Commit == "" {
		return nil, mcpLogOut{}, errors.New("repo requires artifacts or commit (the repository edge attaches to the entry's artifacts)")
	}
	if in.Commit != "" && len(in.Artifacts) > 0 {
		return nil, mcpLogOut{}, errors.New("commit cannot be combined with artifacts (log file paths with artifacts, a repo state with commit)")
	}

	st, found, err := ReadState()
	if err != nil {
		return nil, mcpLogOut{}, err
	}
	if !found {
		return nil, mcpLogOut{}, errors.New("no active session in this directory (aglog session start first)")
	}
	if st.Ended {
		return nil, mcpLogOut{}, errEndedSession(st.SessionID)
	}
	sid := st.SessionID
	actor := st.Actor
	if actor == "" {
		actor = "aglog"
	}

	c := NewClient(LoadConfig())
	// Activity-level attribution (Task 18g) — the CLI's --actor semantics
	// via the shared resolver: absent resolves to [session.actor] at write
	// time; name entries resolve only pre-existing actors; name:type may
	// create with explicit provenance. Resolved BEFORE any ensure-write so
	// a bad spec records nothing at all.
	actorIDs, err := resolveActivityActors(c, in.Actors, sid)
	if err != nil {
		return nil, mcpLogOut{}, err
	}
	mentionIDs, err := EnsureConcepts(c, in.Mentions)
	if err != nil {
		return nil, mcpLogOut{}, err
	}
	var repoID string
	if in.Repo != "" {
		if repoID, err = EnsureRepository(c, in.Repo, "", ""); err != nil {
			return nil, mcpLogOut{}, err
		}
	}
	var artifactIDs []string
	if in.Commit != "" {
		id, err := EnsureArtifact(c, in.Commit, "")
		if err != nil {
			return nil, mcpLogOut{}, err
		}
		if err := attachArtifactCommit(c, id, in.Commit, actor); err != nil {
			return nil, mcpLogOut{}, err
		}
		if repoID != "" {
			if err := attachArtifactRepository(c, id, repoID, actor); err != nil {
				return nil, mcpLogOut{}, err
			}
		}
		artifactIDs = append(artifactIDs, id)
	}
	for _, p := range in.Artifacts {
		id, err := EnsureArtifact(c, p, "")
		if err != nil {
			return nil, mcpLogOut{}, err
		}
		if repoID != "" {
			if err := attachArtifactRepository(c, id, repoID, actor); err != nil {
				return nil, mcpLogOut{}, err
			}
		}
		artifactIDs = append(artifactIDs, id)
	}
	// "produced" is emitted as [] (never null) even when unset — the CLI's
	// explicit-empty-array rule (log.go); mentions is already non-nil.
	if artifactIDs == nil {
		artifactIDs = []string{}
	}

	doc := map[string]any{
		"@type":    "Activity",
		"kind":     kind,
		"summary":  in.Summary,
		"at":       nowUTC(),
		"session":  sid,
		"mentions": mentionIDs,
		"produced": artifactIDs,
	}
	if in.Detail != "" {
		doc["detail"] = in.Detail
	}
	if outcome != "" {
		doc["outcome"] = outcome
	}
	// actors was resolved before any ensure-write (see above).
	doc["actors"] = actorIDs
	ids, err := c.Post([]map[string]any{doc}, actor, fmt.Sprintf("%s: %s", kind, in.Summary), false)
	if err != nil {
		return nil, mcpLogOut{}, err
	}
	if len(ids) == 0 {
		return nil, mcpLogOut{}, errors.New("log: server returned no document ids")
	}
	st.LastActivityID = ids[0]
	if err := WriteState(st); err != nil {
		return nil, mcpLogOut{}, err
	}
	return nil, mcpLogOut{ID: ids[0]}, nil
}

// --- aglog_know ------------------------------------------------------------

type mcpKnowIn struct {
	Statement string   `json:"statement" jsonschema:"durable lesson statement"`
	About     []string `json:"about,omitempty" jsonschema:"concept labels the statement is about"`
	Detail    string   `json:"detail,omitempty" jsonschema:"detail payload (inline text)"`
}

type mcpKnowOut struct {
	ID string `json:"id"`
}

// mcpKnowTool records a durable lesson — CmdKnow (know.go) without the
// flag/stdin plumbing: discovered_in defaults to the active session's
// last activity, exactly as the CLI attributes it.
func mcpKnowTool(_ context.Context, _ *mcp.CallToolRequest, in mcpKnowIn) (*mcp.CallToolResult, mcpKnowOut, error) {
	statement := strings.TrimSpace(in.Statement)
	if statement == "" {
		return nil, mcpKnowOut{}, errors.New("know requires a statement")
	}
	st, found, err := ReadState()
	if err != nil {
		return nil, mcpKnowOut{}, err
	}
	if found && st.Ended {
		return nil, mcpKnowOut{}, errEndedSession(st.SessionID)
	}
	actor := st.Actor
	if actor == "" {
		actor = "aglog"
	}

	c := NewClient(LoadConfig())
	aboutIDs, err := EnsureConcepts(c, in.About)
	if err != nil {
		return nil, mcpKnowOut{}, err
	}
	doc := map[string]any{
		"@type":     "Knowledge",
		"statement": statement,
		"at":        nowUTC(),
		"about":     aboutIDs, // required Set
	}
	if in.Detail != "" {
		doc["detail"] = in.Detail
	}
	if found {
		if disc := st.LastActivityID; disc != "" {
			doc["discovered_in"] = disc
		}
	}
	ids, err := c.Post([]map[string]any{doc}, actor, "know: "+truncate(statement, 80), false)
	if err != nil {
		return nil, mcpKnowOut{}, err
	}
	if len(ids) == 0 {
		return nil, mcpKnowOut{}, errors.New("know: server returned no document ids")
	}
	return nil, mcpKnowOut{ID: ids[0]}, nil
}

// --- aglog_session ---------------------------------------------------------

type mcpSessionIn struct {
	Action        mcpSessionAction `json:"action" jsonschema:"start|end"`
	Project       string           `json:"project,omitempty" jsonschema:"project name (required for start)"`
	Actor         string           `json:"actor,omitempty" jsonschema:"actor name (required for start)"`
	ActorType     mcpActorType     `json:"actor_type,omitempty" jsonschema:"agent|human|automation — the actor's type (default agent)"`
	Summary       string           `json:"summary,omitempty" jsonschema:"what this session will do"`
	Model         string           `json:"model,omitempty" jsonschema:"model name running this session (telemetry)"`
	Provider      string           `json:"provider,omitempty" jsonschema:"provider serving the model (telemetry)"`
	ParentSession string           `json:"parent_session,omitempty" jsonschema:"id of the session that delegated this one (bare or Session/-prefixed)"`
	Repo          string           `json:"repo,omitempty" jsonschema:"repository slug — ensures a Repository node and links Session.repository"`
	RepoRemote    string           `json:"repo_remote,omitempty" jsonschema:"repository clone URL (sets/updates Repository.remote)"`
	RepoPath      string           `json:"repo_path,omitempty" jsonschema:"repository local path (sets/updates Repository.path)"`
}

type mcpSessionOut struct {
	ID string `json:"id"`
}

// mcpSessionTool starts or ends a session — sessionStart/sessionEnd
// (session.go) without the flag plumbing, with the SAME state-file binding
// as the CLI: a harness spawns `aglog mcp` in its cwd, and `.aglog-
// session.json` there scopes the session for every subsequent tool call.
func mcpSessionTool(_ context.Context, _ *mcp.CallToolRequest, in mcpSessionIn) (*mcp.CallToolResult, mcpSessionOut, error) {
	switch in.Action {
	case "start":
		return mcpSessionStart(in)
	case "end":
		return mcpSessionEnd()
	default:
		return nil, mcpSessionOut{}, fmt.Errorf("unknown session action %q (allowed: start, end)", in.Action)
	}
}

func mcpSessionStart(in mcpSessionIn) (*mcp.CallToolResult, mcpSessionOut, error) {
	if in.Actor == "" || in.Project == "" {
		return nil, mcpSessionOut{}, errors.New("session start requires actor and project")
	}
	// actor_type: CLI whitelist + default agent (session.go, Task 18g).
	actorType := string(in.ActorType)
	if actorType == "" {
		actorType = "agent"
	}
	if !actorTypeAllowed(actorType) {
		return nil, mcpSessionOut{}, fmt.Errorf("unknown actor_type %q (allowed: %s)", actorType, allowedActorTypes())
	}
	c := NewClient(LoadConfig())
	actorID, err := EnsureActor(c, in.Actor, actorType)
	if err != nil {
		return nil, mcpSessionOut{}, err
	}
	projectID, err := EnsureProject(c, in.Project, "")
	if err != nil {
		return nil, mcpSessionOut{}, err
	}
	var repoID string
	if in.Repo != "" {
		if repoID, err = EnsureRepository(c, in.Repo, in.RepoRemote, in.RepoPath); err != nil {
			return nil, mcpSessionOut{}, err
		}
	}
	// Delegation topology (session.go): bare or Session/-prefixed id of an
	// EXISTING session — existence-checked so a typo can never mint a
	// dangling edge.
	var parentID string
	if in.ParentSession != "" {
		pid := in.ParentSession
		if !strings.HasPrefix(pid, "Session/") {
			pid = "Session/" + pid
		}
		pdoc, found, err := c.GetOne(pid)
		if err != nil {
			return nil, mcpSessionOut{}, err
		}
		if !found || typeOf(pdoc) != "Session" {
			return nil, mcpSessionOut{}, errSessionNotFound(pid)
		}
		parentID = pid
	}

	doc := map[string]any{
		"@type":      "Session",
		"actor":      actorID,
		"project":    projectID,
		"started_at": nowUTC(),
		"cwd":        mustGetwd(),
	}
	if in.Summary != "" {
		doc["summary"] = in.Summary
	}
	if repoID != "" {
		doc["repository"] = repoID
	}
	if in.Model != "" {
		doc["model"] = in.Model
	}
	if in.Provider != "" {
		doc["provider"] = in.Provider
	}
	if parentID != "" {
		doc["parent"] = parentID
	}
	ids, err := c.Post([]map[string]any{doc}, in.Actor, "session start: "+in.Project, false)
	if err != nil {
		return nil, mcpSessionOut{}, err
	}
	if len(ids) == 0 {
		return nil, mcpSessionOut{}, errors.New("session start: server returned no document ids")
	}
	if err := WriteState(State{SessionID: ids[0], Actor: in.Actor, Project: in.Project, ProjectID: projectID}); err != nil {
		return nil, mcpSessionOut{}, err
	}
	return nil, mcpSessionOut{ID: ids[0]}, nil
}

func mcpSessionEnd() (*mcp.CallToolResult, mcpSessionOut, error) {
	st, found, err := ReadState()
	if err != nil {
		return nil, mcpSessionOut{}, err
	}
	if !found {
		return nil, mcpSessionOut{}, errors.New("no active session in this directory (aglog session start first)")
	}
	c := NewClient(LoadConfig())
	doc, ok, err := c.GetOne(st.SessionID)
	if err != nil {
		return nil, mcpSessionOut{}, err
	}
	if !ok {
		return nil, mcpSessionOut{}, fmt.Errorf("session %s not found in db", st.SessionID)
	}
	doc["ended_at"] = nowUTC()
	if err := c.Replace(doc, st.Actor, "session end"); err != nil {
		return nil, mcpSessionOut{}, err
	}
	// Keep the state file but mark the session ended so a later
	// log/know refuses with a pointed error (session.go).
	st.Ended = true
	if err := WriteState(st); err != nil {
		return nil, mcpSessionOut{}, err
	}
	return nil, mcpSessionOut{ID: st.SessionID}, nil
}

// --- server assembly -------------------------------------------------------

// mcpEnumSchema builds the JSON Schema for a string enum vocabulary.
func mcpEnumSchema(values []string) *jsonschema.Schema {
	enum := make([]any, len(values))
	for i, v := range values {
		enum[i] = v
	}
	return &jsonschema.Schema{Type: "string", Enum: enum}
}

// mcpInputSchema infers the input schema for a tool's In type, overriding
// the named enum types with explicit enum schemas (plain inference maps a
// named string to bare "string"). Static: fixed types, so a construction
// failure is a programming error and panics at init.
func mcpInputSchema[T any](overrides map[reflect.Type]*jsonschema.Schema) *jsonschema.Schema {
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: overrides})
	if err != nil {
		panic(err)
	}
	return s
}

var (
	mcpLogInSchema = mcpInputSchema[mcpLogIn](map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[mcpLogKind](): mcpEnumSchema(activityKinds),
		reflect.TypeFor[mcpOutcome](): mcpEnumSchema(activityOutcomes),
	})
	mcpSessionInSchema = mcpInputSchema[mcpSessionIn](map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[mcpSessionAction](): mcpEnumSchema([]string{"start", "end"}),
		reflect.TypeFor[mcpActorType]():     mcpEnumSchema(actorTypes),
	})
)

// NewMCPServer builds the aglog MCP server: four typed tools over the
// domain core. JSON schemas are generated from the input structs (the
// SDK's AddTool inference); the vocabularies surface as real enums.
// aglog_link is deferred to v2 (plan Task 19b) — curation stays with the
// weekly review cron for now.
func NewMCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "aglog", Version: aglogVersion}, nil)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "aglog_query",
		Description: "Hybrid search (vector + term fallback) over Knowledge and Activity documents in the agent activity graph. Returns structured hits: id, type, statement/summary, at, about (concept labels).",
	}, mcpQueryTool)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "aglog_log",
		Description: "Record one Activity in the active session (kind: decide|document|fix|implement|investigate|verify). actors are attribution entries (name, or name:type to create a new actor with explicit provenance; absent = the session's primary actor). repo attaches to the entry's artifacts and requires artifacts or commit; commit (a repo-state pin) cannot be combined with artifacts.",
		InputSchema: mcpLogInSchema,
	}, mcpLogTool)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "aglog_know",
		Description: "Record a durable lesson (Knowledge), attributed to the active session's last activity.",
	}, mcpKnowTool)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "aglog_session",
		Description: "Start or end a work session in this directory. start names the primary actor (actor, actor_type: agent|human|automation, default agent) and binds the session to .aglog-session.json exactly as the CLI; end stamps ended_at and refuses further log/know until a new start.",
		InputSchema: mcpSessionInSchema,
	}, mcpSessionTool)
	return s
}

// CmdMCP runs the MCP stdio server (plan Task 19b): newline-delimited
// JSON-RPC on stdin/stdout, spawned on demand by a harness (no daemon —
// the same spawn model as the desktop app's server launcher, FR-18).
// EOF on stdin (a harness exiting without a goodbye) ends the session
// and the process exits 0.
func CmdMCP(args []string) error {
	if len(args) > 0 {
		return errors.New("usage: aglog mcp (MCP stdio server; no arguments)")
	}
	return NewMCPServer().Run(context.Background(), &mcp.StdioTransport{})
}
