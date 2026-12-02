package internal

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// Commit-cadence gate (plan Task 18h): one logical event = exactly ONE
// TerminusDB commit. The write fan-out (one commit per Ensure* document)
// was 53% of the live DB's commit log (167/316: 62 ensure concept, 37
// ensure artifact, 33 attach, 31 pin, 3 ensure project, 1 ensure
// repository) — every commit mints an immutable delta layer plus rollup
// layers, so commit-per-doc is the disk-growth multiplier. These tests
// read /api/log (the commit ledger) around single command invocations
// against throwaway DBs: the wire contract (payload shapes) is unchanged,
// only the commit cadence collapses.

// commitEntry is one /api/log ValidCommit.
type commitEntry struct {
	Author    string  `json:"author"`
	Message   string  `json:"message"`
	Timestamp float64 `json:"timestamp"`
}

// commitLog returns the DB's full commit ledger, newest first.
func commitLog(t *testing.T, c *Client) []commitEntry {
	t.Helper()
	data, status, err := c.do("GET", "/api/log/"+c.cfg.Account+"/"+c.cfg.DB, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status < 200 || status >= 300 {
		t.Fatalf("/api/log: HTTP %d: %s", status, truncate(string(data), 300))
	}
	var entries []commitEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("decode /api/log: %v; body: %s", err, truncate(string(data), 300))
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Timestamp > entries[j].Timestamp })
	return entries
}

// TestLogCommitCadence: `aglog log` with 3 NEW mentions + a new commit
// artifact + --repo produces EXACTLY 1 commit (the pre-batching fan-out
// measured ~8: ensure concept ×3, ensure repository, ensure artifact, pin
// artifact commit, attach artifact repository, activity). The single
// commit carries the LOGICAL message "<kind>: <summary>" — not
// "ensure concept X" noise.
func TestLogCommitCadence(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Cadence Log"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	before := commitLog(t, c)
	err := CmdLog([]string{"--kind", "implement",
		"--summary", "one commit per logical event",
		"--mentions", "cadence-alpha, cadence-beta, cadence-gamma",
		"--commit", "cadenc01", "--repo", "cadence-repo"})
	if err != nil {
		t.Fatal(err)
	}
	after := commitLog(t, c)
	if got := len(after) - len(before); got != 1 {
		t.Fatalf("aglog log: %d commits (want exactly 1)", got)
	}
	newest := after[0]
	if newest.Message != "implement: one commit per logical event" {
		t.Fatalf("commit message = %q, want the logical message %q", newest.Message, "implement: one commit per logical event")
	}
	if newest.Author != "hermes" {
		t.Fatalf("commit author = %q, want hermes (the event's actor)", newest.Author)
	}
	// the single commit still lands every document of the event
	for _, id := range []string{
		"Concept/cadence-alpha", "Concept/cadence-beta", "Concept/cadence-gamma",
		"Repository/cadence-repo", ArtifactID("cadenc01"),
	} {
		if _, found, err := c.GetOne(id); err != nil || !found {
			t.Fatalf("%s missing after log (found=%v err=%v)", id, found, err)
		}
	}
	adoc, _, err := c.GetOne(ArtifactID("cadenc01"))
	if err != nil {
		t.Fatal(err)
	}
	if str(adoc, "commit") != "cadenc01" || str(adoc, "repository") != "Repository/cadence-repo" {
		t.Fatalf("commit artifact not pinned/attached inline: %v", adoc)
	}
	st, _, _ := ReadState()
	if !strings.HasPrefix(st.LastActivityID, "Activity/") {
		t.Fatalf("last activity not recorded in state: %+v", st)
	}
	ldoc, found, err := c.GetOne(st.LastActivityID)
	if err != nil || !found {
		t.Fatalf("activity %s missing: %v", st.LastActivityID, err)
	}
	if len(idList(ldoc, "mentions")) != 3 || len(idList(ldoc, "produced")) != 1 {
		t.Fatalf("bad activity edges: %v", ldoc)
	}
}

// TestKnowCommitCadence: `aglog know` with 3 NEW about-concepts produces
// EXACTLY 1 commit with the logical "know: <statement>" message.
func TestKnowCommitCadence(t *testing.T) {
	setupCmdDB(t)
	if err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Cadence Know"}); err != nil {
		t.Fatal(err)
	}
	c := NewClient(LoadConfig())
	before := commitLog(t, c)
	err := CmdKnow([]string{"cadence lessons land in one commit", "--about", "cadence-x, cadence-y, cadence-z"})
	if err != nil {
		t.Fatal(err)
	}
	after := commitLog(t, c)
	if got := len(after) - len(before); got != 1 {
		t.Fatalf("aglog know: %d commits (want exactly 1)", got)
	}
	if after[0].Message != "know: cadence lessons land in one commit" {
		t.Fatalf("commit message = %q, want the logical message", after[0].Message)
	}
	if after[0].Author != "hermes" {
		t.Fatalf("commit author = %q, want hermes", after[0].Author)
	}
	for _, id := range []string{"Concept/cadence-x", "Concept/cadence-y", "Concept/cadence-z"} {
		if _, found, err := c.GetOne(id); err != nil || !found {
			t.Fatalf("%s missing after know (found=%v err=%v)", id, found, err)
		}
	}
	kdocs, err := c.KnowledgeDocs()
	if err != nil || len(kdocs) != 1 {
		t.Fatalf("knowledge doc missing: %d docs, err %v", len(kdocs), err)
	}
	if len(kdocs[0].About()) != 3 {
		t.Fatalf("about edges lost: %+v", kdocs[0])
	}
}

// TestSessionStartCommitCadence: `aglog session start` with a new actor +
// project + repository produces EXACTLY 1 commit (pre-batching: 3 ensures
// + the session post = 4) with the logical "session start: <project>"
// message. All four documents land in it.
func TestSessionStartCommitCadence(t *testing.T) {
	setupCmdDB(t)
	c := NewClient(LoadConfig())
	before := commitLog(t, c)
	err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Cadence Session",
		"--repo", "cadence-repo", "--model", "test-model", "--provider", "test-provider"})
	if err != nil {
		t.Fatal(err)
	}
	after := commitLog(t, c)
	if got := len(after) - len(before); got != 1 {
		t.Fatalf("aglog session start: %d commits (want exactly 1)", got)
	}
	if after[0].Message != "session start: Cadence Session" {
		t.Fatalf("commit message = %q, want the logical message", after[0].Message)
	}
	if after[0].Author != "hermes" {
		t.Fatalf("commit author = %q, want hermes", after[0].Author)
	}
	for _, id := range []string{"Actor/hermes", "Project/cadence-session", "Repository/cadence-repo"} {
		if _, found, err := c.GetOne(id); err != nil || !found {
			t.Fatalf("%s missing after session start (found=%v err=%v)", id, found, err)
		}
	}
	st, _, _ := ReadState()
	sdoc, found, err := c.GetOne(st.SessionID)
	if err != nil || !found {
		t.Fatalf("session %s missing: %v", st.SessionID, err)
	}
	if str(sdoc, "repository") != "Repository/cadence-repo" {
		t.Fatalf("session repository edge lost: %v", sdoc)
	}
}
