package assistantwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type inheritedTaskSpawn struct {
	ReadScopes json.RawMessage `json:"read_scopes,omitempty"`
	Title      string          `json:"title"`
	Prompt     string          `json:"prompt"`
}

// TaskSpawnInput contains the task_spawn tool arguments. The caller identity and authority come from the session.
type TaskSpawnInput struct {
	inheritedTaskSpawn
	Tier   string `json:"tier"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Speed  string `json:"speed"`
}

func (a TaskSpawnInput) OverridesExecution() bool {
	return a.Tier != "" || a.Model != "" || a.Effort != "" || a.Speed != ""
}

// DecodeTaskSpawn keeps the original two-field format while the collaboration roles experiment is off.
func DecodeTaskSpawn(raw json.RawMessage, rolesEnabled bool) (TaskSpawnInput, error) {
	var a TaskSpawnInput
	var dst any = &a.inheritedTaskSpawn
	if rolesEnabled {
		dst = &a
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return TaskSpawnInput{}, fmt.Errorf("task_spawn arguments: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return TaskSpawnInput{}, errors.New("task_spawn expects one JSON object")
	}
	a.Title, a.Prompt = strings.TrimSpace(a.Title), strings.TrimSpace(a.Prompt)
	if a.Title == "" || a.Prompt == "" {
		return TaskSpawnInput{}, errors.New("task_spawn requires title and prompt; nothing was started")
	}
	a.Tier = strings.TrimPrefix(strings.TrimSpace(a.Tier), "@")
	a.Model, a.Effort, a.Speed = strings.TrimSpace(a.Model), strings.TrimSpace(a.Effort), strings.TrimSpace(a.Speed)
	return a, nil
}
