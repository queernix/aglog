package internal

import (
	"errors"
	"flag"
	"fmt"
)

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
	agent := fs.String("agent", "", "agent name (required)")
	project := fs.String("project", "", "project name (required)")
	projectDesc := fs.String("project-desc", "", "project description (applied only at creation)")
	summary := fs.String("summary", "", "what this session will do")
	repo := fs.String("repo", "", "repository slug — ensures a Repository node and links Session.repository")
	repoRemote := fs.String("repo-remote", "", "repository clone URL (sets/updates Repository.remote)")
	repoPath := fs.String("repo-path", "", "repository local path (sets/updates Repository.path)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *agent == "" || *project == "" {
		return errors.New("session start requires --agent and --project")
	}

	c := NewClient(LoadConfig())
	agentID, err := EnsureAgent(c, *agent)
	if err != nil {
		return err
	}
	projectID, err := EnsureProject(c, *project, *projectDesc)
	if err != nil {
		return err
	}
	// --repo: ensure the Repository node and attach the session to it
	// (Task 18e). Empty --repo-remote/--repo-path leave stored values alone.
	var repoID string
	if *repo != "" {
		repoID, err = EnsureRepository(c, *repo, *repoRemote, *repoPath)
		if err != nil {
			return err
		}
	}

	doc := map[string]any{
		"@type":      "Session",
		"agent":      agentID,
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
	ids, err := c.Post([]map[string]any{doc}, *agent, "session start: "+*project, false)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return errors.New("session start: server returned no document ids")
	}
	if err := WriteState(State{SessionID: ids[0], Agent: *agent, Project: *project, ProjectID: projectID}); err != nil {
		return err
	}
	fmt.Println(ids[0])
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
	if err := c.Replace(doc, st.Agent, "session end"); err != nil {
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
