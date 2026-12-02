package internal

import (
	"errors"
	"flag"
	"fmt"
	"strings"
)

// errSessionNotFound reports a missing (or non-Session) id; wraps ErrNotFound
// so callers map it to not-found via errors.Is, not message matching (the
// standard not-found error shape, mirroring errProjectNotFound).
func errSessionNotFound(id string) error {
	return sentinelErrorf(ErrNotFound, "session %s not found", id)
}

// CmdSession dispatches `aglog session start|end`.
func CmdSession(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: aglog session start|end")
	}
	switch args[0] {
	case "start":
		return sessionStart(args[1:])
	case "end":
		return sessionEnd(args[1:])
	default:
		return fmt.Errorf("unknown session subcommand %q", args[0])
	}
}

func sessionStart(args []string) error {
	fs := flag.NewFlagSet("session start", flag.ExitOnError)
	actor := fs.String("actor", "", "actor name (required)")
	actorType := fs.String("actor-type", "agent", "actor type: "+allowedActorTypes()+" (default agent)")
	project := fs.String("project", "", "project name (required)")
	projectDesc := fs.String("project-desc", "", "project description (applied only at creation)")
	summary := fs.String("summary", "", "what this session will do")
	repo := fs.String("repo", "", "repository slug — ensures a Repository node and links Session.repository")
	repoRemote := fs.String("repo-remote", "", "repository clone URL (sets/updates Repository.remote)")
	repoPath := fs.String("repo-path", "", "repository local path (sets/updates Repository.path)")
	model := fs.String("model", "", "model name running this session (telemetry)")
	provider := fs.String("provider", "", "provider name serving the model (telemetry)")
	parentSession := fs.String("parent-session", "", "id of the session that delegated this one (bare or Session/-prefixed)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *actor == "" || *project == "" {
		return errors.New("session start requires --actor and --project")
	}
	// --actor-type whitelist, the --outcome pattern: fail BEFORE the DB so
	// no partial state is recorded (Task 18g).
	if !actorTypeAllowed(*actorType) {
		return fmt.Errorf("unknown actor_type %q (allowed: %s)", *actorType, allowedActorTypes())
	}

	c := NewClient(LoadConfig())
	// ONE commit per logical event (Task 18h): the actor, project and
	// repository (all referenced by the Session) and the Session itself
	// land together in a single array POST with the logical message.
	b := newWriteBatch(c)
	actorID, err := b.addActor(*actor, *actorType)
	if err != nil {
		return err
	}
	projectID, err := b.addProject(*project, *projectDesc)
	if err != nil {
		return err
	}
	// --repo: ensure the Repository node and attach the session to it
	// (Task 18e). Empty --repo-remote/--repo-path leave stored values
	// alone; drift on non-empty args queues a residual Replace after the
	// event's commit (the rare path).
	var repoID string
	if *repo != "" {
		if repoID, err = b.addRepository(*repo, *repoRemote, *repoPath); err != nil {
			return err
		}
	}
	// --parent-session (Task 18f): delegation topology. Bare or
	// Session/-prefixed id of an EXISTING session — existence-checked so a
	// typo can never mint a dangling edge; not-found is the standard
	// not-found error shape and no session is created.
	var parentID string
	if *parentSession != "" {
		pid := *parentSession
		if !strings.HasPrefix(pid, "Session/") {
			pid = "Session/" + pid
		}
		pdoc, found, err := c.GetOne(pid)
		if err != nil {
			return err
		}
		if !found || typeOf(pdoc) != "Session" {
			return errSessionNotFound(pid)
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
	if *summary != "" {
		doc["summary"] = *summary
	}
	if repoID != "" {
		doc["repository"] = repoID
	}
	if *model != "" {
		doc["model"] = *model
	}
	if *provider != "" {
		doc["provider"] = *provider
	}
	if parentID != "" {
		doc["parent"] = parentID
	}
	id, err := b.flush(doc, *actor, "session start: "+*project)
	if err != nil {
		return err
	}
	if err := WriteState(State{SessionID: id, Actor: *actor, Project: *project, ProjectID: projectID}); err != nil {
		return err
	}
	fmt.Println(id)
	return nil
}

func sessionEnd(args []string) error {
	fs := flag.NewFlagSet("session end", flag.ExitOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, found, err := ReadState()
	if err != nil {
		return err
	}
	if !found {
		return errors.New("no active session in this directory (aglog session start first)")
	}
	c := NewClient(LoadConfig())
	doc, ok, err := c.GetOne(st.SessionID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("session %s not found in db", st.SessionID)
	}
	doc["ended_at"] = nowUTC()
	if err := c.Replace(doc, st.Actor, "session end"); err != nil {
		return err
	}
	// Keep the state file but mark the session ended so a later
	// log/know refuses with a pointed error instead of silently attaching.
	st.Ended = true
	if err := WriteState(st); err != nil {
		return err
	}
	fmt.Println("ended " + st.SessionID)
	return nil
}
