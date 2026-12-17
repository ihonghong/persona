package codexhooks

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
)

// HooksListError is one path/message load error from a hooks/list entry. Its
// fields are unexported so the library record adds no exported-field ratchet.
type HooksListError struct {
	path    string
	message string
}

// Path returns the error's file path.
func (e HooksListError) Path() string { return e.path }

// Message returns the error message.
func (e HooksListError) Message() string { return e.message }

// HooksListEntry is one entry of Codex 0.172's hooks/list "data": cwd, command
// metadata, and path/message errors/warnings. Fields are unexported; the private
// wire DTO in UnmarshalJSON preserves the decoding of the raw hooks/list shape.
type HooksListEntry struct {
	cwd      string
	hooks    []json.RawMessage
	errors   []HooksListError
	warnings []string
}

// Cwd returns the entry's working directory.
func (e HooksListEntry) Cwd() string { return e.cwd }

// Hooks returns the raw hook command records.
func (e HooksListEntry) Hooks() []json.RawMessage { return e.hooks }

// Errors returns the load errors.
func (e HooksListEntry) Errors() []HooksListError { return e.errors }

// Warnings returns the load warnings.
func (e HooksListEntry) Warnings() []string { return e.warnings }

// UnmarshalJSON decodes the hooks/list entry into private fields.
func (e *HooksListEntry) UnmarshalJSON(data []byte) error {
	var wire struct {
		Cwd    string            `json:"cwd"`
		Hooks  []json.RawMessage `json:"hooks"`
		Errors []struct {
			Path    string
			Message string
		} `json:"errors"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	e.cwd, e.hooks, e.warnings = wire.Cwd, wire.Hooks, wire.Warnings
	e.errors = make([]HooksListError, len(wire.Errors))
	for i, err := range wire.Errors {
		e.errors[i] = HooksListError{path: err.Path, message: err.Message}
	}
	return nil
}

// realPath resolves symlinks as far as they exist, matching the node package's
// realPath (a nil codexListPass evaluates via filepath.EvalSymlinks).
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

// TrustIssues returns the doctor findings for the hooks/list entries of one
// Codex home. installed says Persona's hooks.json was present and validated.
func TrustIssues(entries []HooksListEntry, home string, lang i18n.Lang, installed bool) []string {
	var issues []string
	found := false
	path := filepath.Join(home, "hooks.json")
	for _, entry := range entries {
		persona := false
		for _, raw := range entry.hooks {
			if !IsPersonaHook(raw) {
				continue
			}
			persona, found = true, true
			var hook struct {
				EventName, TrustStatus, HandlerType string
				Async, Enabled                      bool
				TimeoutSec                          int
			}
			_ = json.Unmarshal(raw, &hook)
			if hook.TrustStatus != "trusted" && hook.TrustStatus != "managed" {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_trust", i18n.Args{"path": path, "status": hook.TrustStatus}))
			}
			if !hook.Enabled || !hook.Async || hook.HandlerType != "command" || hook.TimeoutSec <= 0 || hook.TimeoutSec > 5 ||
				strings.EqualFold(hook.EventName, "PermissionRequest") {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_unsafe", i18n.Args{"path": path}))
			}
		}
		for _, err := range entry.errors {
			errorPath := err.path
			if !filepath.IsAbs(errorPath) {
				errorPath = filepath.Join(home, errorPath)
			}
			if realPath(errorPath) == realPath(path) || err.path == "" && persona {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_load_error", i18n.Args{"path": path}))
			}
		}
		if persona && len(entry.warnings) > 0 {
			issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_load_error", i18n.Args{"path": path}))
		}
	}
	if installed && !found {
		issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_not_loaded", i18n.Args{"path": path}))
	}
	return issues
}
