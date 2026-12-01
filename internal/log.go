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

// activityOutcomes is the fixed Activity outcome vocabulary (alphabetical
// for deterministic error messages).
var activityOutcomes = []string{"blocked", "failed", "ok"}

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
	outcome := fs.String("outcome", "", "ok|failed|blocked (structured result of this activity)")
	commit := fs.String("commit", "", "commit hash — pins the repo state as one artifact {path: hash, commit: hash}")
	// --actor is repeatable (pair-work sets): name (pre-existing actor) or
	// name:type (may create a new actor with explicit provenance). Absent
	// resolves to [session.actor] at write time — every stored activity is
	// self-describing (Task 18g).
	var actorSpecs []string
	fs.Func("actor", "actor attribution, repeatable: name or name:type (type: "+allowedActorTypes()+")",
		func(s string) error {
			actorSpecs = append(actorSpecs, s)
			return nil
		})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *kind == "" || *summary == "" {
		return errors.New("log requires --kind and --summary")
	}
	if !slices.Contains(activityKinds, *kind) {
		return fmt.Errorf("unknown kind %q (allowed: %s)", *kind, strings.Join(activityKinds, ", "))
	}
	// --outcome: CLI whitelist, fail-before-DB (the --kind pattern);
	// absent = unset (the optional schema field stays absent).
	if *outcome != "" && !slices.Contains(activityOutcomes, *outcome) {
		return fmt.Errorf("unknown outcome %q (allowed: %s)", *outcome, strings.Join(activityOutcomes, ", "))
	}
	// PINNED DECISION (Task 18e, RECONCILED in 18f): --repo requires
	// --artifacts OR --commit — the repository edge attaches to the entry's
	// artifacts (file paths via --artifacts, the commit artifact via
	// --commit); with neither there would be nothing to attach and user
	// intent would be dropped. Checked before any write so no partial
	// state is recorded.
	if *repo != "" && *artifacts == "" && *commit == "" {
		return errors.New("--repo requires --artifacts or --commit (the repository edge attaches to the entry's artifacts)")
	}
	// PINNED DECISION (Task 18f): --commit together with --artifacts is a
	// usage error — --commit pins exactly ONE commit artifact (path = hash);
	// file paths belong to --artifacts. Checked before any write so no
	// partial state is recorded.
	if *commit != "" && *artifacts != "" {
		return errors.New("--commit cannot be combined with --artifacts (log file paths with --artifacts, a repo state with --commit)")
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
	actor := st.Actor
	if actor == "" {
		actor = "aglog"
	}
	// --actor specs (Task 18g): validate the name:type segments BEFORE any
	// write — an invalid actor_type is a usage error, not a DB error.
	for _, spec := range actorSpecs {
		if _, err := parseActorSpec(spec); err != nil {
			return err
		}
	}

	c := NewClient(LoadConfig())
	// Activity-level attribution (Task 18g): resolve the actors set BEFORE
	// any ensure-write so a bad spec records nothing at all.
	actorIDs, err := resolveActivityActors(c, actorSpecs, sid)
	if err != nil {
		return err
	}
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
	// --commit (Task 18f): pin the repo state as exactly ONE artifact
	// {path: hash, commit: hash}, with the repository edge when --repo is
	// given. Mutually exclusive with --artifacts (checked above).
	if *commit != "" {
		id, err := EnsureArtifact(c, *commit, *artifactsKind)
		if err != nil {
			return err
		}
		if err := attachArtifactCommit(c, id, *commit, actor); err != nil {
			return err
		}
		if repoID != "" {
			if err := attachArtifactRepository(c, id, repoID, actor); err != nil {
				return err
			}
		}
		artifactIDs = append(artifactIDs, id)
	}
	for _, p := range splitCSV(*artifacts) {
		id, err := EnsureArtifact(c, p, *artifactsKind)
		if err != nil {
			return err
		}
		if repoID != "" {
			if err := attachArtifactRepository(c, id, repoID, actor); err != nil {
				return err
			}
		}
		artifactIDs = append(artifactIDs, id)
	}
	// "produced" is emitted as [] (never null) even when --artifacts and
	// --commit are unset. rc3 settles Set properties as optional-on-insert —
	// an absent Set would be a legal insert — but the CLI always emits the
	// explicit empty array: explicit beats absent, so CLI writes and
	// hand-crafted writes agree on one document shape. mentions/about come
	// from EnsureConcepts, which already returns a non-nil empty slice.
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
		"mentions": mentionIDs,  // Set: emitted explicitly (rc3: optional-on-insert; [] beats absent)
		"produced": artifactIDs, // Set: emitted explicitly (rc3: optional-on-insert; [] beats absent)
		"actors":   actorIDs,    // Set: written EXPLICITLY (never empty — default resolves [session.actor])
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
	if *outcome != "" {
		doc["outcome"] = *outcome
	}

	ids, err := c.Post([]map[string]any{doc}, actor, fmt.Sprintf("%s: %s", *kind, *summary), false)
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

// attachArtifactCommit pins Artifact.commit on an existing artifact via
// read-modify-write (PUT replaces wholesale, so the full fetched document is
// re-sent with the pinned hash). Idempotent: an artifact already carrying
// the same commit is left untouched (no commit). Task 18f: --commit creates
// the artifact as {path: hash} and pins commit = hash in one logical step.
func attachArtifactCommit(c *Client, artifactID, commit, author string) error {
	doc, found, err := c.GetOne(artifactID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("artifact %s not found in db", artifactID)
	}
	if str(doc, "commit") == commit {
		return nil
	}
	doc["commit"] = commit
	return c.Replace(doc, author, "pin artifact commit "+commit)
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
