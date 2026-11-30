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
	return os.WriteFile(StateFile, b, 0o600)
}
