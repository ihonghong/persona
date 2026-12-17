// Package codexapptest simulates the Codex app-server for node subprocess tests.
//
//persona:layer testkit
package codexapptest

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Serve runs the fake app-server with the node fixture's rollout format and lookup.
func Serve[E any](t *testing.T, openThread func() *E, writeHeader func(path, thread, cwd string), lookup func(home, id string) (string, string)) {
	lazy := os.Getenv("PERSONA_FAKE_CODEX_LAZY") == "1"
	var pendingPath, pendingCwd string
	thread := os.Getenv("PERSONA_FAKE_CODEX_THREAD")
	home := cmp.Or(os.Getenv("CODEX_HOME"), filepath.Join(os.Getenv("HOME"), ".codex"))
	trace := os.Getenv("PERSONA_FAKE_CODEX_TRACE")
	_ = os.WriteFile(os.Getenv("PERSONA_FAKE_CODEX_ADDRESS"), []byte(os.Getenv("EXAMPLE_BASE")), 0o600)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ThreadID     string
				Cwd          string
				IncludeTurns bool
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 || m.Method == "" {
			continue // a notification, or the node answering a request of ours
		}
		if lazy {
			f, err := os.OpenFile(filepath.Join(trace, "methods"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(f, m.Method)
			f.Close()
			if pendingPath != "" && (m.Method == "thread/read" && m.Params.IncludeTurns && m.Params.ThreadID == thread || m.Method == "turn/start") {
				writeHeader(pendingPath, thread, pendingCwd)
				pendingPath = ""
			}
		}
		var result any = map[string]any{}
		if trace != "" {
			method := strings.ReplaceAll(m.Method, "/", "-")
			if err := os.WriteFile(filepath.Join(trace, method), sc.Bytes(), 0o600); err != nil {
				b, _ := json.Marshal(map[string]any{"id": m.ID, "error": map[string]any{"code": -32603, "message": "write failed"}})
				fmt.Println(string(b))
				continue
			}
		}
		if m.Method == "initialize" {
			if trace != "" {
				if err := os.WriteFile(filepath.Join(trace, "codex-home"), []byte(home), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result = map[string]any{"codexHome": home}
		}
		if m.Method == "thread/start" || m.Method == "thread/resume" {
			if openThread != nil {
				if err := openThread(); err != nil {
					b, _ := json.Marshal(map[string]any{"id": m.ID, "error": err})
					fmt.Println(string(b))
					continue
				}
			}
			if record := os.Getenv("PERSONA_FAKE_CODEX_START"); record != "" {
				_ = os.WriteFile(record, append([]byte(nil), sc.Bytes()...), 0o600)
			}
			path := os.Getenv("PERSONA_FAKE_CODEX_PATH")
			if m.Method == "thread/start" && os.Getenv("PERSONA_FAKE_CODEX_LOOKUP_HOME") == "1" {
				now := time.Now()
				day := filepath.Join(home, "sessions", filepath.FromSlash(now.Format("2006/01/02")))
				if err := os.MkdirAll(day, 0o700); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(day, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
				if lazy {
					pendingPath, pendingCwd = path, m.Params.Cwd
					path = ""
				} else {
					writeHeader(path, thread, m.Params.Cwd)
				}
			}
			if m.Method == "thread/resume" && os.Getenv("PERSONA_FAKE_CODEX_LOOKUP_HOME") == "1" {
				path, thread = lookup(home, m.Params.ThreadID)
				if path == "" {
					b, _ := json.Marshal(map[string]any{"id": m.ID, "error": map[string]any{"code": -32602, "message": "thread absent from this Codex home"}})
					fmt.Println(string(b))
					continue
				}
			}
			reply := map[string]any{"thread": map[string]any{"id": thread, "path": path}}
			if sandbox := os.Getenv("PERSONA_FAKE_CODEX_SANDBOX"); sandbox != "" {
				reply["approvalPolicy"], reply["sandbox"] = cmp.Or(os.Getenv("PERSONA_FAKE_CODEX_APPROVAL"), "untrusted"), map[string]any{"type": sandbox}
			}
			result = reply
		}
		if m.Method == "turn/start" && os.Getenv("PERSONA_FAKE_CODEX_COMPLETE") == "1" {
			result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
		}
		if m.Method == "thread/backgroundTerminals/list" {
			result = map[string]any{"data": []any{}}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
		fmt.Println(string(b))
		if m.Method == "turn/start" && os.Getenv("PERSONA_FAKE_CODEX_COMPLETE") == "1" {
			done, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
				"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "completed"},
			}})
			fmt.Println(string(done))
		}
	}
}
