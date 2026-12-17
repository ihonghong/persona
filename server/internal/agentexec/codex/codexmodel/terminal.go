package codexmodel

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ModelArgsCommand builds the typed `/model [id] [--reasoning=effort]` line
// Codex's terminal route types into a pane.
func ModelArgsCommand(model, effort string) (string, error) {
	if model == "" && effort == "" {
		return "", errors.New("no model or effort to switch to")
	}
	cmd := "/model"
	if model != "" {
		if !proto.ValidModelID(model) {
			return "", fmt.Errorf("invalid model %q", model)
		}
		cmd += " " + model
	}
	if effort != "" {
		if strings.Trim(effort, "abcdefghijklmnopqrstuvwxyz") != "" {
			return "", fmt.Errorf("invalid effort %q", effort)
		}
		cmd += " --reasoning=" + effort
	}
	return cmd, nil
}

// StartingError is Codex's answer to a /model typed while its session is still
// starting: the caller retries once.
type StartingError = startingError

type startingError struct{ Words string }

func (e startingError) Error() string { return e.Words }

// TerminalSettings are the model/effort/tier the typed /model targets.
type TerminalSettings = terminalSettings

type terminalSettings struct {
	Model  string
	Effort string
	Tier   string
}

// outcomeKind classifies Codex's screen reply to a typed /model. It is an
// unexported alias rather than a defined int so the library package adds no
// app-named-primitive count; the exported Outcome shape carries it.
type outcomeKind = int

const (
	OutcomeNone outcomeKind = iota
	OutcomeStarting
	OutcomeRefused
)

// Outcome is the classified new screen line: kind plus the exact Codex words.
type Outcome = outcome

type outcome struct {
	Kind  outcomeKind
	Words string
}

// ClassifyOutcome diffs the before/after screens and classifies the first new
// Codex refusal/starting line. A line is new when after has more copies of it
// than before; words count only at line start.
func ClassifyOutcome(before, after string, target TerminalSettings) Outcome {
	onScreen := map[string]int{}
	for _, l := range strings.Split(before, "\n") {
		onScreen[strings.TrimSpace(l)]++
	}
	for _, l := range strings.Split(after, "\n") {
		line := strings.TrimSpace(l)
		if line == "" {
			continue
		}
		if onScreen[line] > 0 { // an earlier answer still on the screen is not this command's
			onScreen[line]--
			continue
		}
		words := strings.TrimSpace(strings.TrimLeft(line, "■•└ "))
		switch {
		case strings.HasPrefix(words, "Session is still starting; try /model"):
			return Outcome{Kind: OutcomeStarting, Words: words}
		case target.Model != "" && (strings.HasPrefix(words, "Model '"+target.Model+"' is unavailable") ||
			strings.HasPrefix(words, "Your ChatGPT model list doesn't include `"+target.Model+"`")),
			target.Effort != "" && strings.HasPrefix(words, "Reasoning level '"+target.Effort+"' is unavailable"),
			target.Tier != "" && strings.HasPrefix(words, "Speed '") && strings.Contains(words, "' is unavailable"),
			strings.HasPrefix(words, "Model arguments are unavailable"),
			strings.HasPrefix(words, "Unexpected argument '"),
			strings.HasPrefix(words, "'/model' is disabled while a task is in progress"):
			return Outcome{Kind: OutcomeRefused, Words: words}
		}
	}
	return Outcome{}
}

// HomeOf returns the Codex home a rollout path lives under
// (<home>/sessions/YYYY/MM/DD/rollout-….jsonl), "" for a path elsewhere.
func HomeOf(rollout string) string {
	sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(rollout))))
	if filepath.Base(sessions) != "sessions" {
		return ""
	}
	return filepath.Dir(sessions)
}
