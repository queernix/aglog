package internal

import (
	"encoding/json"
	"errors"
	"os"
)

// StateFile lives in the working directory: cwd == session scope.
const StateFile = ".aglog-session.json"

type State struct {
	SessionID      string `json:"session_id"`
	Agent          string `json:"agent"`
	Project        string `json:"project"`
	ProjectID      string `json:"project_id"`
	LastActivityID string `json:"last_activity_id,omitempty"`
}

func ReadState() (State, bool, error) {
	b, err := os.ReadFile(StateFile)
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, false, err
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
