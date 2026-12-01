package internal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// StateFile lives in the working directory: cwd == session scope.
const StateFile = ".aglog-session.json"

type State struct {
	SessionID      string `json:"session_id"`
	Actor          string `json:"actor"`
	Project        string `json:"project"`
	ProjectID      string `json:"project_id"`
	LastActivityID string `json:"last_activity_id,omitempty"`
	// Ended is stamped by `aglog session end`: the session document is
	// closed, and log/know must refuse to attach to it. A new
	// `aglog session start` overwrites the state and clears it.
	Ended bool `json:"ended,omitempty"`
}

// errEndedSession is the shared refusal log/know raise when the state file
// references an already-ended session, so a closed session can never
// silently accumulate documents.
func errEndedSession(id string) error {
	return fmt.Errorf("session %s has ended (run aglog session start to begin a new session)", id)
}

func ReadState() (State, bool, error) {
	b, err := os.ReadFile(StateFile)
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	// stateFile dual-decodes the legacy "agent" key (Go cannot carry two
	// json tags on one field): pre-18g binaries wrote the actor under it,
	// and an in-flight old-binary state file must not silently degrade
	// commit provenance until the next session start.
	var sf struct {
		State
		Agent string `json:"agent"`
	}
	if err := json.Unmarshal(b, &sf); err != nil {
		return State{}, false, err
	}
	st := sf.State
	if st.Actor == "" && sf.Agent != "" {
		st.Actor = sf.Agent
		fmt.Fprintln(os.Stderr,
			"aglog: session state is pre-actor (legacy agent field); consider restarting the session with the new binary")
	}
	return st, st.SessionID != "", nil
}

func WriteState(st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	// Atomic write: create a temp file in the same directory (same
	// filesystem → rename is atomic), then rename over the state file. A
	// crash mid-write can never leave a truncated .aglog-session.json.
	tmp, err := os.CreateTemp(".", StateFile+"*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	// os.CreateTemp creates 0o600 files; rename preserves the mode.
	return os.Rename(tmpName, StateFile)
}
