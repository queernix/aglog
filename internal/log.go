package internal

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
)

// activityKinds is the fixed Activity kind vocabulary (alphabetical for
// deterministic error messages).
var activityKinds = []string{"decide", "document", "fix", "implement", "investigate", "verify"}

// CmdLog records one Activity in the current (or --session) session.
func CmdLog(args []string) error {
	fs := flag.NewFlagSet("log", flag.ExitOnError)
	kind := fs.String("kind", "", "investigate|implement|verify|fix|decide|document (required)")
	summary := fs.String("summary", "", "one-line summary (required)")
	detail := fs.String("detail", "", "detail payload: file path, or - for stdin")
	mentions := fs.String("mentions", "", "comma-separated concept labels")
	artifacts := fs.String("artifacts", "", "comma-separated produced file paths")
	artifactsKind := fs.String("artifact-kind", "", "kind for created artifacts (report|code|config|data)")
	relatedTo := fs.String("related-to", "", "comma-separated related Activity ids")
	partOf := fs.String("part-of", "", "parent Activity id")
	sessionID := fs.String("session", "", "override session id (default: state file)")
	repo := fs.String("repo", "", "repository slug — attaches Artifact.repository to every artifact of this entry")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *kind == "" || *summary == "" {
		return errors.New("log requires --kind and --summary")
	}
	if !slices.Contains(activityKinds, *kind) {
		return fmt.Errorf("unknown kind %q (allowed: %s)", *kind, strings.Join(activityKinds, ", "))
	}
	// PINNED DECISION (Task 18e): --repo without --artifacts is an ERROR, not
	// a silent no-op — the repository edge attaches to the entry's artifacts,
	// so there would be nothing to attach and user intent would be dropped.
	// Checked before any write so no partial state is recorded.
	if *repo != "" && *artifacts == "" {
		return errors.New("--repo requires --artifacts (the repository edge attaches to the entry's artifacts)")
	}

	st, found, err := ReadState()
	if err != nil {
		return err
	}
	sid := *sessionID
	if sid == "" {
		if !found {
			return errors.New("no active session in this directory (aglog session start first)")
		}
		if st.Ended {
			return errEndedSession(st.SessionID)
		}
		sid = st.SessionID
	}
	agent := st.Agent
	if agent == "" {
		agent = "aglog"
	}

	c := NewClient(LoadConfig())
	mentionIDs, err := EnsureConcepts(c, splitCSV(*mentions))
	if err != nil {
		return err
	}
	// --repo (Task 18e): ensure the Repository node; remote/path are not
	// settable from `log` (empty args leave stored values alone).
	var repoID string
	if *repo != "" {
		repoID, err = EnsureRepository(c, *repo, "", "")
		if err != nil {
			return err
		}
	}
	var artifactIDs []string
	for _, p := range splitCSV(*artifacts) {
		id, err := EnsureArtifact(c, p, *artifactsKind)
		if err != nil {
			return err
		}
		if repoID != "" {
			if err := attachArtifactRepository(c, id, repoID, agent); err != nil {
				return err
			}
		}
		artifactIDs = append(artifactIDs, id)
	}
	// "produced" is a required Set: it must serialize as [] (never null)
	// even when --artifacts is unset. mentions/about come from
	// EnsureConcepts, which already returns a non-nil empty slice.
	if artifactIDs == nil {
		artifactIDs = []string{}
	}

	detailStr, err := readDetail(*detail)
	if err != nil {
		return err
	}

	doc := map[string]any{
		"@type":    "Activity",
		"kind":     *kind,
		"summary":  *summary,
		"at":       nowUTC(),
		"session":  sid,
		"mentions": mentionIDs,  // required Set: empty array is legal
		"produced": artifactIDs, // required Set: empty array is legal
	}
	if detailStr != "" {
		doc["detail"] = detailStr
	}
	if *partOf != "" {
		doc["part_of"] = *partOf
	}
	if rel := splitCSV(*relatedTo); len(rel) > 0 {
		doc["related_to"] = rel
	}

	ids, err := c.Post([]map[string]any{doc}, agent, fmt.Sprintf("%s: %s", *kind, *summary), false)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return errors.New("log: server returned no document ids")
	}
	if found {
		st.LastActivityID = ids[0]
		if err := WriteState(st); err != nil {
			return err
		}
	}
	fmt.Println(ids[0])
	return nil
}

// attachArtifactRepository sets Artifact.repository on an existing artifact
// via read-modify-write (PUT replaces wholesale, so the full fetched document
// is re-sent with the new edge). Idempotent: an artifact already pointing at
// repoID is left untouched (no commit). A differing existing repository is
// overwritten — the caller logging the artifact declares its repo, and the
// repository edge + hash-shaped path identify commits sufficiently (Task 18e).
func attachArtifactRepository(c *Client, artifactID, repoID, author string) error {
	doc, found, err := c.GetOne(artifactID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("artifact %s not found in db", artifactID)
	}
	if str(doc, "repository") == repoID {
		return nil
	}
	doc["repository"] = repoID
	return c.Replace(doc, author, "attach artifact repository "+repoID)
}
