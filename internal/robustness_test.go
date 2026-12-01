package internal

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- Fix 1: malformed 200 responses from Post must surface as errors,
// never panics. A body of `null` unmarshals into a nil []string, and the
// commands used to index ids[0] unguarded.

// nullIDsStub fakes a TerminusDB that answers 200 `[]` to every GET (no
// documents exist) and 200 `null` to every POST (no created ids returned).
func nullIDsStub(t *testing.T) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte("null"))
			return
		}
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(ts.Close)
	t.Setenv("AGLOG_URL", ts.URL)
}

func TestSessionStartMalformedPostIDs(t *testing.T) {
	nullIDsStub(t)
	chdirTemp(t)
	err := CmdSession([]string{"start", "--actor", "hermes", "--project", "Malformed"})
	if err == nil {
		t.Fatal("session start with a malformed 200 response must return an error, got nil")
	}
}

func TestLogMalformedPostIDs(t *testing.T) {
	nullIDsStub(t)
	chdirTemp(t)
	err := CmdLog([]string{"--session", "Session/x", "--kind", "investigate", "--summary", "s"})
	if err == nil {
		t.Fatal("log with a malformed 200 response must return an error, got nil")
	}
}

func TestKnowMalformedPostIDs(t *testing.T) {
	nullIDsStub(t)
	chdirTemp(t)
	err := CmdKnow([]string{"a lesson"})
	if err == nil {
		t.Fatal("know with a malformed 200 response must return an error, got nil")
	}
}

// --- Fix 2: a trailing slash on AGLOG_URL must not double the path
// (http://host///api/info style requests 404).

func TestClientTrailingSlashBaseURL(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if strings.Contains(r.URL.Path, "//") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(ts.Close)
	t.Setenv("AGLOG_URL", ts.URL+"/")
	c := NewClient(LoadConfig())
	if !c.Ping() {
		t.Fatalf("Ping failed with a trailing-slash AGLOG_URL (request path %q)", gotPath)
	}
	if gotPath != "/api/info" {
		t.Fatalf("request path %q, want /api/info", gotPath)
	}
}

// --- Fix 3: WriteState is atomic — a failed or interrupted write must
// never leave a partial .aglog-session.json behind, and no temp file may
// survive a successful write. (Crash-mid-write itself is not directly
// testable; these pin the observable rename contract.)

func TestWriteStateAtomicContract(t *testing.T) {
	dir := chdirTemp(t)
	st := State{SessionID: "Session/abc", Actor: "hermes", Project: "xdmod", ProjectID: "Project/xdmod"}
	if err := WriteState(st); err != nil {
		t.Fatal(err)
	}
	got, found, err := ReadState()
	if err != nil || !found || got.SessionID != st.SessionID {
		t.Fatalf("state round-trip after atomic write: got=%+v found=%v err=%v", got, found, err)
	}
	fi, err := os.Stat(filepath.Join(dir, StateFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode %v, want 0o600", fi.Mode().Perm())
	}
	tmps, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(tmps) != 0 {
		t.Fatalf("temp files left behind after successful write: %v", tmps)
	}
}

func TestWriteStatePreservesStateOnWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions; failure mode not reproducible")
	}
	dir := chdirTemp(t)
	if err := WriteState(State{SessionID: "Session/old", Actor: "a", Project: "p", ProjectID: "Project/p"}); err != nil {
		t.Fatal(err)
	}
	// A read-only directory makes creating the replacement file impossible
	// (the crash/ENOSPC-mid-write stand-in). The old in-place os.WriteFile
	// truncated the existing file instead — corrupting state on failure.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := WriteState(State{SessionID: "Session/new", Actor: "a", Project: "p", ProjectID: "Project/p"})
	if err == nil {
		t.Fatal("WriteState must fail when the replacement file cannot be created")
	}
	got, found, rerr := ReadState()
	if rerr != nil || !found || got.SessionID != "Session/old" {
		t.Fatalf("failed write corrupted the previous state: got=%+v found=%v err=%v", got, found, rerr)
	}
	tmps, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(tmps) != 0 {
		t.Fatalf("temp files left behind after failed write: %v", tmps)
	}
}

// --- Fix 4: required Set fields must serialize as [] (never null) when
// the corresponding flag is unset. The server rejects null for a Set.

func TestLogPayloadUnsetArtifactsSerializeAsEmptyArray(t *testing.T) {
	var posts []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			posts = append(posts, string(b))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`["Activity/x"]`))
			return
		}
		// The default actors resolution fetches the session document
		// (Task 18g): serve the --session override target.
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"@type":"Session","@id":"Session/x","actor":"Actor/hermes","started_at":"2026-12-01T00:00:00Z"}]`))
	}))
	t.Cleanup(ts.Close)
	t.Setenv("AGLOG_URL", ts.URL)
	chdirTemp(t)
	if err := CmdLog([]string{"--session", "Session/x", "--kind", "investigate", "--summary", "s"}); err != nil {
		t.Fatal(err)
	}
	var body string
	for _, p := range posts {
		if strings.Contains(p, `"@type":"Activity"`) {
			body = p
		}
	}
	if body == "" {
		t.Fatalf("no Activity document captured; posts=%q", posts)
	}
	var docs []map[string]any
	if err := json.Unmarshal([]byte(body), &docs); err != nil {
		t.Fatalf("decode captured payload %q: %v", body, err)
	}
	if len(docs) != 1 {
		t.Fatalf("captured %d docs, want 1: %s", len(docs), body)
	}
	v, ok := docs[0]["produced"].([]any)
	if !ok || len(v) != 0 {
		t.Fatalf(`"produced" must serialize as [] when --artifacts is unset, payload: %s`, body)
	}
	m, ok := docs[0]["mentions"].([]any)
	if !ok || len(m) != 0 {
		t.Fatalf(`"mentions" must serialize as [] when --mentions is unset, payload: %s`, body)
	}
}
