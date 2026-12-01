package internal

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// newMCPSession wires an MCP client to the aglog server over the SDK's
// in-memory transport (the SDK's own client harness, per plan Task 19b
// step 2): server.Connect first, then client.Connect — the pattern from
// mcp/client_example_test.go.
func newMCPSession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	server := NewMCPServer()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverSide, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "aglog-mcp-test", Version: "v0.0.0"}, nil).
		Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// mcpCall invokes a tool and asserts the call succeeded at the protocol
// level (a tool-level error still returns a result; CallTool returns an
// error only for protocol-level failures).
func mcpCall(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", name, err)
	}
	return res
}

// mcpDecode unmarshals the structured content of a successful tool result
// into the typed output struct (plan step 2: "structured hits decode").
func mcpDecode(t *testing.T, res *mcp.CallToolResult, dst any) {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", mcpResultText(t, res))
	}
	if res.StructuredContent == nil {
		t.Fatal("no structured content in result")
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
}

// mcpResultText concatenates the text content blocks of a result.
func mcpResultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// mcpExpectError asserts the tool call fails as an MCP TOOL error (result
// with IsError, never a panic and never a protocol error) and that the
// message contains wantSub.
func mcpExpectError(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, wantSub string) {
	t.Helper()
	res := mcpCall(t, cs, name, args)
	if !res.IsError {
		t.Fatalf("%s: expected tool error, got success: %+v", name, res.StructuredContent)
	}
	if text := mcpResultText(t, res); !strings.Contains(text, wantSub) {
		t.Fatalf("%s: error text %q does not contain %q", name, text, wantSub)
	}
}

func TestMCPToolsListed(t *testing.T) {
	setupCmdDB(t)
	cs := newMCPSession(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	want := []string{"aglog_know", "aglog_log", "aglog_query", "aglog_session"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v, want %v", names, want)
	}
}

func TestMCPQueryHits(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "MCP Query"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "implement", "--summary", "built the typed vector fallback wrappers"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdKnow([]string{"the vector index needs a term fallback", "--about", "terminusdb"}); err != nil {
		t.Fatal(err)
	}
	cs := newMCPSession(t)
	res := mcpCall(t, cs, "aglog_query", map[string]any{"query": "vector fallback"})
	var out mcpQueryOut
	mcpDecode(t, res, &out)
	if len(out.Hits) < 2 {
		t.Fatalf("expected knowledge and activity hits, got %+v", out.Hits)
	}
	var knowledge, activity *mcpHit
	for i := range out.Hits {
		h := &out.Hits[i]
		switch {
		case strings.HasPrefix(h.ID, "Knowledge/"):
			knowledge = h
		case strings.HasPrefix(h.ID, "Activity/"):
			activity = h
		}
	}
	if knowledge == nil {
		t.Fatalf("no Knowledge hit in %+v", out.Hits)
	}
	if knowledge.Statement != "the vector index needs a term fallback" {
		t.Fatalf("knowledge statement = %q", knowledge.Statement)
	}
	if knowledge.At == "" {
		t.Fatal("knowledge hit has no at")
	}
	if len(knowledge.About) != 1 || knowledge.About[0] != "terminusdb" {
		t.Fatalf("knowledge about = %v, want [terminusdb] (concept labels)", knowledge.About)
	}
	if activity == nil {
		t.Fatalf("no Activity hit in %+v", out.Hits)
	}
	if activity.Kind != "implement" || activity.Summary != "built the typed vector fallback wrappers" {
		t.Fatalf("activity = %+v", activity)
	}
	if activity.At == "" {
		t.Fatal("activity hit has no at")
	}
}

func TestMCPQueryCountCapsEachKind(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "MCP Query Cap"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"capmote lesson one", "capmote lesson two"} {
		if err := CmdKnow([]string{s}); err != nil {
			t.Fatal(err)
		}
	}
	cs := newMCPSession(t)
	res := mcpCall(t, cs, "aglog_query", map[string]any{"query": "capmote", "count": 1})
	var out mcpQueryOut
	mcpDecode(t, res, &out)
	n := 0
	for _, h := range out.Hits {
		if strings.HasPrefix(h.ID, "Knowledge/") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("count=1 must cap knowledge hits at 1, got %d (%+v)", n, out.Hits)
	}
}

func TestMCPQueryNoMatches(t *testing.T) {
	setupCmdDB(t)
	cs := newMCPSession(t)
	res := mcpCall(t, cs, "aglog_query", map[string]any{"query": "nothing matches this query"})
	var out mcpQueryOut
	mcpDecode(t, res, &out)
	if out.Hits == nil || len(out.Hits) != 0 {
		t.Fatalf("hits = %+v, want empty non-nil array", out.Hits)
	}
}

func TestMCPLogRoundTrip(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "MCP Log"}); err != nil {
		t.Fatal(err)
	}
	cs := newMCPSession(t)
	res := mcpCall(t, cs, "aglog_log", map[string]any{
		"kind":      "implement",
		"summary":   "wrapped the log tool",
		"detail":    "inline detail payload",
		"mentions":  []string{"TerminusDB"},
		"artifacts": []string{"/tmp/aglog-mcp/feature.go"},
		"outcome":   "ok",
		"repo":      "aglog",
	})
	var out mcpLogOut
	mcpDecode(t, res, &out)
	if !strings.HasPrefix(out.ID, "Activity/") {
		t.Fatalf("id = %q, want Activity/ prefix", out.ID)
	}
	c := NewClient(LoadConfig())
	acts, err := c.Activities()
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 1 {
		t.Fatalf("activities = %d, want 1", len(acts))
	}
	a := acts[0]
	if a.ID() != out.ID || a.Kind() != "implement" || a.Summary() != "wrapped the log tool" ||
		a.Detail() != "inline detail payload" || a.Outcome() != "ok" {
		t.Fatalf("activity round-trip mismatch: %+v", a.Raw())
	}
	if a.SessionID() == "" {
		t.Fatal("activity has no session (state-file binding)")
	}
	if len(a.Mentions()) != 1 || a.Mentions()[0] != "Concept/terminusdb" {
		t.Fatalf("mentions = %v", a.Mentions())
	}
	if len(a.Produced()) != 1 {
		t.Fatalf("produced = %v", a.Produced())
	}
	arts, err := c.Artifacts()
	if err != nil {
		t.Fatal(err)
	}
	if len(arts) != 1 || arts[0].RepositoryID() != "Repository/aglog" {
		t.Fatalf("artifact repo edge missing: %+v", arts)
	}
	st, found, err := ReadState()
	if err != nil || !found {
		t.Fatalf("state: found=%v err=%v", found, err)
	}
	if st.LastActivityID != out.ID {
		t.Fatalf("state last_activity_id = %q, want %q", st.LastActivityID, out.ID)
	}
}

func TestMCPLogCommitRoundTrip(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "MCP Commit"}); err != nil {
		t.Fatal(err)
	}
	cs := newMCPSession(t)
	res := mcpCall(t, cs, "aglog_log", map[string]any{
		"kind":    "implement",
		"summary": "pinned a repo state",
		"commit":  "0198ab",
		"repo":    "aglog",
	})
	var out mcpLogOut
	mcpDecode(t, res, &out)
	c := NewClient(LoadConfig())
	arts, err := c.Artifacts()
	if err != nil {
		t.Fatal(err)
	}
	if len(arts) != 1 {
		t.Fatalf("artifacts = %d, want 1 (the commit artifact)", len(arts))
	}
	if arts[0].Commit() != "0198ab" || arts[0].RepositoryID() != "Repository/aglog" {
		t.Fatalf("commit artifact = %+v", arts[0].Raw())
	}
}

func TestMCPLogValidationErrors(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "MCP Log Errors"}); err != nil {
		t.Fatal(err)
	}
	cs := newMCPSession(t)
	// invalid kind: rejected by the input schema's enum (decide|document|fix|implement|investigate|verify)
	mcpExpectError(t, cs, "aglog_log", map[string]any{"kind": "shipit", "summary": "bad kind"}, "shipit does not equal any of")
	// invalid outcome: rejected by the input schema's enum (ok|failed|blocked)
	mcpExpectError(t, cs, "aglog_log", map[string]any{"kind": "fix", "summary": "bad outcome", "outcome": "maybe"}, "maybe does not equal any of")
	// repo requires artifacts or commit (the CLI's reconciled rule)
	mcpExpectError(t, cs, "aglog_log", map[string]any{"kind": "fix", "summary": "repo alone", "repo": "aglog"}, "repo requires artifacts or commit")
	// commit cannot be combined with artifacts (the CLI's reconciled rule)
	mcpExpectError(t, cs, "aglog_log", map[string]any{
		"kind": "fix", "summary": "both", "commit": "a1b2c3", "artifacts": []string{"/tmp/x"},
	}, "cannot be combined with artifacts")
	// no partial writes: every rule is checked before any DB call
	acts, err := NewClient(LoadConfig()).Activities()
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 0 {
		t.Fatalf("failed calls wrote %d activities", len(acts))
	}
}

func TestMCPKnowRoundTrip(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "MCP Know"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdLog([]string{"--kind", "investigate", "--summary", "seed activity"}); err != nil {
		t.Fatal(err)
	}
	st, _, err := ReadState()
	if err != nil {
		t.Fatal(err)
	}
	cs := newMCPSession(t)
	res := mcpCall(t, cs, "aglog_know", map[string]any{
		"statement": "stdio servers exit cleanly on EOF",
		"about":     []string{"mcp"},
		"detail":    "the transport closes the session",
	})
	var out mcpKnowOut
	mcpDecode(t, res, &out)
	if !strings.HasPrefix(out.ID, "Knowledge/") {
		t.Fatalf("id = %q, want Knowledge/ prefix", out.ID)
	}
	ks, err := NewClient(LoadConfig()).KnowledgeDocs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ks) != 1 {
		t.Fatalf("knowledge docs = %d, want 1", len(ks))
	}
	k := ks[0]
	if k.ID() != out.ID || k.Statement() != "stdio servers exit cleanly on EOF" ||
		k.Detail() != "the transport closes the session" {
		t.Fatalf("knowledge round-trip mismatch: %+v", k.Raw())
	}
	if len(k.About()) != 1 || k.About()[0] != "Concept/mcp" {
		t.Fatalf("about = %v", k.About())
	}
	// same as the CLI: discovered_in attributes to the active session's last activity
	if k.DiscoveredIn() != st.LastActivityID {
		t.Fatalf("discovered_in = %q, want %q", k.DiscoveredIn(), st.LastActivityID)
	}
}

func TestMCPSessionChain(t *testing.T) {
	setupCmdDB(t)
	cs := newMCPSession(t)
	// start
	res := mcpCall(t, cs, "aglog_session", map[string]any{
		"action": "start", "actor": "hermes", "project": "MCP Chain", "summary": "chain via mcp",
	})
	var startOut mcpSessionOut
	mcpDecode(t, res, &startOut)
	if !strings.HasPrefix(startOut.ID, "Session/") {
		t.Fatalf("session id = %q", startOut.ID)
	}
	st, found, err := ReadState()
	if err != nil || !found {
		t.Fatalf("state: found=%v err=%v", found, err)
	}
	if st.SessionID != startOut.ID || st.Actor != "hermes" || st.ProjectID != "Project/mcp-chain" {
		t.Fatalf("state = %+v, want session %s", st, startOut.ID)
	}
	// log
	res = mcpCall(t, cs, "aglog_log", map[string]any{"kind": "verify", "summary": "chain log"})
	var logOut mcpLogOut
	mcpDecode(t, res, &logOut)
	// know
	res = mcpCall(t, cs, "aglog_know", map[string]any{"statement": "chain know"})
	var knowOut mcpKnowOut
	mcpDecode(t, res, &knowOut)
	ks, err := NewClient(LoadConfig()).KnowledgeDocs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ks) != 1 || ks[0].DiscoveredIn() != logOut.ID {
		t.Fatalf("chain know discovered_in = %+v", ks)
	}
	// end
	res = mcpCall(t, cs, "aglog_session", map[string]any{"action": "end"})
	var endOut mcpSessionOut
	mcpDecode(t, res, &endOut)
	if endOut.ID != startOut.ID {
		t.Fatalf("ended id = %q, want %q", endOut.ID, startOut.ID)
	}
	st, _, err = ReadState()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Ended {
		t.Fatal("state not marked ended")
	}
	sessions, err := NewClient(LoadConfig()).Sessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.ID() == startOut.ID && s.EndedAt() == "" {
			t.Fatal("ended_at not stamped")
		}
	}
	// a log after end must refuse through the MCP tool too (same as the CLI)
	mcpExpectError(t, cs, "aglog_log", map[string]any{"kind": "fix", "summary": "after end"}, "has ended")
}

func TestMCPSessionTelemetry(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "MCP Parent"}); err != nil {
		t.Fatal(err)
	}
	st, _, err := ReadState()
	if err != nil {
		t.Fatal(err)
	}
	parent := strings.TrimPrefix(st.SessionID, "Session/")
	cs := newMCPSession(t)
	res := mcpCall(t, cs, "aglog_session", map[string]any{
		"action":         "start",
		"actor":          "hermes",
		"project":        "MCP Telemetry",
		"model":          "glm-5.3",
		"provider":       "litellm",
		"parent_session": parent, // bare id: same normalization as the CLI
		"repo":           "aglog",
		"repo_remote":    "https://example.com/aglog.git",
		"repo_path":      "/Volumes/Development/aglog",
	})
	var out mcpSessionOut
	mcpDecode(t, res, &out)
	sessions, err := NewClient(LoadConfig()).Sessions()
	if err != nil {
		t.Fatal(err)
	}
	var s *Session
	for i := range sessions {
		if sessions[i].ID() == out.ID {
			s = &sessions[i]
		}
	}
	if s == nil {
		t.Fatalf("session %s not in db", out.ID)
	}
	if s.Model() != "glm-5.3" || s.Provider() != "litellm" {
		t.Fatalf("telemetry = model %q provider %q", s.Model(), s.Provider())
	}
	if s.ParentID() != st.SessionID {
		t.Fatalf("parent = %q, want %q", s.ParentID(), st.SessionID)
	}
	if s.RepositoryID() != "Repository/aglog" {
		t.Fatalf("repository = %q", s.RepositoryID())
	}
	raw, found, err := NewClient(LoadConfig()).GetOne("Repository/aglog")
	if err != nil || !found {
		t.Fatalf("repository doc: found=%v err=%v", found, err)
	}
	repo := parseRepository(raw)
	if repo.Remote() != "https://example.com/aglog.git" || repo.Path() != "/Volumes/Development/aglog" {
		t.Fatalf("repository remote/path = %q / %q", repo.Remote(), repo.Path())
	}
}

func TestMCPSessionEndWithoutState(t *testing.T) {
	setupCmdDB(t) // chdirTemp: no .aglog-session.json exists
	cs := newMCPSession(t)
	mcpExpectError(t, cs, "aglog_session", map[string]any{"action": "end"}, "no active session")
}

func TestMCPSessionStartRequiresActorAndProject(t *testing.T) {
	setupCmdDB(t)
	cs := newMCPSession(t)
	mcpExpectError(t, cs, "aglog_session", map[string]any{"action": "start", "actor": "hermes"}, "actor and project")
	mcpExpectError(t, cs, "aglog_session", map[string]any{"action": "start", "project": "No Actor"}, "actor and project")
	mcpExpectError(t, cs, "aglog_session", map[string]any{"action": "rewind"}, "rewind does not equal any of")
}

func TestMCPLogKnowAfterCLISessionEnd(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "CLI Ended"}); err != nil {
		t.Fatal(err)
	}
	if err := CmdSession([]string{"end"}); err != nil {
		t.Fatal(err)
	}
	cs := newMCPSession(t)
	mcpExpectError(t, cs, "aglog_log", map[string]any{"kind": "fix", "summary": "after cli end"}, "has ended")
	mcpExpectError(t, cs, "aglog_know", map[string]any{"statement": "after cli end"}, "has ended")
}

// buildAglog builds the real CLI binary once per test for the subprocess
// stdio smoke test. The module root is resolved from this source file,
// not the cwd, because the test runs from a chdir'd temp dir.
func buildAglog(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Dir(filepath.Dir(thisFile)) // .../aglog/internal/x_test.go → .../aglog
	bin := filepath.Join(t.TempDir(), "aglog")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func TestMCPStdioSmoke(t *testing.T) {
	setupCmdDB(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAglog(t)

	// EOF on stdin (a harness that exits without saying goodbye) must end
	// the server cleanly: exit code 0, no hang.
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	eofCmd := exec.Command(bin, "mcp")
	eofCmd.Dir = cwd
	eofCmd.Stdin = devnull
	if err := eofCmd.Run(); err != nil {
		t.Fatalf("aglog mcp with EOF stdin must exit cleanly: %v", err)
	}

	// End-to-end over real stdio: spawn `aglog mcp` via the SDK's
	// CommandTransport and run session start → log → query round-trips
	// against the isolated DB, in the temp cwd (state-file binding).
	ctx := context.Background()
	cmd := exec.Command(bin, "mcp")
	cmd.Dir = cwd
	transport := &mcp.CommandTransport{Command: cmd}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "aglog-smoke", Version: "v0.0.0"}, nil).
		Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("stdio connect: %v", err)
	}
	listRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listRes.Tools) != 4 {
		t.Fatalf("stdio tool list = %d tools, want 4", len(listRes.Tools))
	}

	res := mcpCall(t, cs, "aglog_session", map[string]any{
		"action": "start", "actor": "hermes", "project": "Stdio Smoke",
	})
	var startOut mcpSessionOut
	mcpDecode(t, res, &startOut)

	res = mcpCall(t, cs, "aglog_log", map[string]any{"kind": "implement", "summary": "stdio round trip"})
	var logOut mcpLogOut
	mcpDecode(t, res, &logOut)
	if !strings.HasPrefix(logOut.ID, "Activity/") {
		t.Fatalf("stdio log id = %q", logOut.ID)
	}

	res = mcpCall(t, cs, "aglog_query", map[string]any{"query": "stdio round trip"})
	var q mcpQueryOut
	mcpDecode(t, res, &q)
	foundHit := false
	for _, h := range q.Hits {
		if h.ID == logOut.ID {
			foundHit = true
		}
	}
	if !foundHit {
		t.Fatalf("stdio query did not return the logged activity: %+v", q.Hits)
	}

	// Close = close stdin → the server exits on its own (CommandTransport
	// Close waits for the process; a hang would fail the test).
	if err := cs.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestMCPActorFields pins the Task 18g actor surface of the MCP tools:
// aglog_session start takes actor + actor_type (enum-validated, default agent)
// and aglog_log takes actors entries — name resolves only pre-existing
// actors, name:type creates with explicit provenance, absent resolves to
// [session.actor] at write time (the CLI --actor semantics, verbatim).
func TestMCPActorFields(t *testing.T) {
	setupCmdDB(t)
	cs := newMCPSession(t)

	// session start via MCP with a human actor_type
	res := mcpCall(t, cs, "aglog_session", map[string]any{
		"action": "start", "actor": "hermes", "actor_type": "human", "project": "MCP Actors",
	})
	var startOut mcpSessionOut
	mcpDecode(t, res, &startOut)
	c := NewClient(LoadConfig())
	hermes, found, err := c.GetOne("Actor/hermes")
	if err != nil || !found {
		t.Fatalf("Actor/hermes missing: %v %v", found, err)
	}
	if str(hermes, "actor_type") != "human" {
		t.Fatalf("actor_type must land on the actor doc: %v", hermes)
	}

	// default actors: log without the field resolves [session.actor]
	res = mcpCall(t, cs, "aglog_log", map[string]any{"kind": "implement", "summary": "default actor"})
	var logOut mcpLogOut
	mcpDecode(t, res, &logOut)
	doc, _, _ := c.GetOne(logOut.ID)
	if got := idList(doc, "actors"); len(got) != 1 || got[0] != "Actor/hermes" {
		t.Fatalf("default actors = %v, want [Actor/hermes]", got)
	}

	// name:type creates a new actor; the activity carries the deviation set
	res = mcpCall(t, cs, "aglog_log", map[string]any{"kind": "decide", "summary": "pair decision",
		"actors": []string{"jamie:human"}})
	mcpDecode(t, res, &logOut)
	doc, _, _ = c.GetOne(logOut.ID)
	if got := idList(doc, "actors"); len(got) != 1 || got[0] != "Actor/jamie" {
		t.Fatalf("deviating actors = %v, want [Actor/jamie]", got)
	}
	jamie, found, _ := c.GetOne("Actor/jamie")
	if !found || str(jamie, "actor_type") != "human" {
		t.Fatalf("jamie must exist with explicit human provenance: %v", jamie)
	}

	// bare name resolves only a pre-existing actor — unknown is an error
	mcpExpectError(t, cs, "aglog_log", map[string]any{"kind": "verify", "summary": "ghost",
		"actors": []string{"ghost"}}, "a new actor requires a type segment")

	// invalid actor_type is rejected by the enum schema before the handler
	mcpExpectError(t, cs, "aglog_session", map[string]any{"action": "start",
		"actor": "bogus", "actor_type": "robot", "project": "Nope"}, "does not equal any of")
}
