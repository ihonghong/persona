package herdr

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/herdrcore"
)

// fakeHC is a scriptable herdr-core socket (JSON-RPC 2.0, one message per
// line), copied from the node test fake for the package's white-box tests.
type fakeHC struct {
	sock string

	mu     sync.Mutex
	log    []herdrCall
	terms  []map[string]any
	doc    any
	docVer float64
	ran    int
	screen map[string]string
	on     map[string]func(p map[string]any) any
	framed func(net.Conn, *bufio.Reader)
	subs   []net.Conn
	subbed chan struct{}
}

type hcFail struct{ Kind string }

type herdrCall struct {
	Method string
	Params map[string]any
}

func (c herdrCall) String() string {
	b, _ := json.Marshal(c.Params)
	return c.Method + " " + string(b)
}

func newFakeHC(t *testing.T) *fakeHC {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeHC{sock: filepath.Join(dir, "c.sock"), screen: map[string]string{}, on: map[string]func(map[string]any) any{},
		subbed: make(chan struct{}, 8), docVer: 1}
	ln, sock, err := listenHCTest(f.sock)
	f.sock = sock
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ln.Close()
		f.mu.Lock()
		for _, c := range f.subs {
			c.Close()
		}
		f.mu.Unlock()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serveConn(c)
		}
	}()
	return f
}

func (f *fakeHC) serveConn(c net.Conn) {
	r := bufio.NewReader(c)
	for f.serveRequest(c, r) {
	}
}

func (f *fakeHC) serveRequest(c net.Conn, r *bufio.Reader) bool {
	line, err := r.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		c.Close()
		return false
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params map[string]any  `json:"params"`
	}
	_ = json.Unmarshal(line, &req)
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	if req.Method == "hello" && req.Params["framed"] == true && f.framed != nil {
		defer c.Close()
		f.write(c, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"features": []string{"framed", "attach", "resize_notifications"}}})
		f.framed(c, r)
		return false
	}
	if req.Method == "events.subscribe" {
		f.write(c, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"seq": 0, "terminals": []any{}}})
		f.mu.Lock()
		f.subs = append(f.subs, c)
		f.mu.Unlock()
		f.subbed <- struct{}{}
		return false
	}
	f.mu.Lock()
	f.log = append(f.log, herdrCall{Method: req.Method, Params: req.Params})
	h := f.on[req.Method]
	var result any = map[string]any{}
	switch req.Method {
	case "terminal.list":
		result = map[string]any{"terminals": slices.Clone(f.terms), "hidden_finished": 0}
	case "terminal.get":
		result = hcFail{"not_found"}
		for _, t := range f.terms {
			if t["address"] == req.Params["terminal"] {
				result = t
			}
		}
	case "terminal.read":
		result = map[string]any{"text": f.screen[str(req.Params["terminal"])], "complete": true, "how": "screen"}
	case "terminal.label":
		if h != nil {
			break
		}
		for _, t := range f.terms {
			if t["address"] == req.Params["terminal"] {
				labels, _ := t["labels"].(map[string]any)
				if labels == nil {
					labels = map[string]any{}
					for key, value := range t["labels"].(map[string]string) {
						labels[key] = value
					}
				}
				for key, value := range req.Params["labels"].(map[string]any) {
					labels[key] = value
				}
				t["labels"], result = labels, t
			}
		}
	case "doc.get":
		result = map[string]any{"value": f.doc, "version": f.docVer}
	case "doc.set":
		if h != nil {
			break
		}
		if v, _ := req.Params["version"].(float64); v != f.docVer {
			result = hcFail{"conflict"}
		} else {
			f.doc, f.docVer = req.Params["value"], f.docVer+1
			result = map[string]any{"version": f.docVer}
		}
	case "terminal.run":
		if h != nil {
			break
		}
		f.ran++
		cwd, _ := req.Params["cwd"].(string)
		t := hcTerminal(fmt.Sprintf("t%d", 100+f.ran), "", "", 9000+f.ran, "zsh", cwd, "", "", "")
		if l, ok := req.Params["labels"].(map[string]any); ok {
			t["labels"] = l
		}
		f.terms = append(f.terms, t)
		result = t
	}
	f.mu.Unlock()
	if h != nil {
		result = h(req.Params)
	}
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if e, ok := result.(hcFail); ok {
		resp["error"] = map[string]any{"code": -32000, "message": e.Kind, "data": map[string]any{"kind": e.Kind}}
	} else {
		resp["result"] = result
	}
	f.write(c, resp)
	if req.Method == "hello" {
		return true
	}
	c.Close()
	return false
}

func (f *fakeHC) write(c net.Conn, msg any) {
	b, _ := json.Marshal(msg)
	_, _ = c.Write(append(b, '\n'))
}

func (f *fakeHC) push(method string, params any) {
	f.mu.Lock()
	subs := slices.Clone(f.subs)
	f.mu.Unlock()
	for _, c := range subs {
		f.write(c, map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	}
}

func (f *fakeHC) setTerminals(terms ...map[string]any) {
	f.mu.Lock()
	f.terms = terms
	f.mu.Unlock()
}

func (f *fakeHC) setScreen(terminal, text string) {
	f.mu.Lock()
	f.screen[terminal] = text
	f.mu.Unlock()
}

func (f *fakeHC) handle(method string, fn func(p map[string]any) any) {
	f.mu.Lock()
	f.on[method] = fn
	f.mu.Unlock()
}

func (f *fakeHC) trace(methods ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.log {
		if len(methods) > 0 && !slices.Contains(methods, c.Method) ||
			len(methods) == 0 && (c.Method == "terminal.list" || c.Method == "doc.get" || c.Method == "hello") {
			continue
		}
		out = append(out, c.String())
	}
	return out
}

func (f *fakeHC) reset() {
	f.mu.Lock()
	f.log = nil
	f.mu.Unlock()
}

func str(v any) string { s, _ := v.(string); return s }

// hcTerminal is a terminal.list entry.
func hcTerminal(addr, app, state string, fgPid int, fgArgv0, cwd, space, tab, where string) map[string]any {
	t := map[string]any{
		"address": addr, "argv": []string{"zsh"}, "cwd": cwd, "state": "live", "created_ms": 1, "screen": "exact",
		"cols": 120, "rows": 40, "pid": fgPid - 1, "title": "✳ " + addr, "turn": 1, "labels": map[string]string{},
		"status": nil,
	}
	if app != "" {
		t["status"] = map[string]any{"app": app, "state": state}
	}
	if fgPid > 0 {
		t["foreground"] = map[string]any{"pid": fgPid, "name": "2.1.0", "argv": []string{fgArgv0}, "cwd": cwd}
	}
	if space != "" {
		t["labels"] = map[string]string{herdrSpaceLabel: space, herdrTabLabel: tab, herdrWhereLabel: where}
	}
	return t
}

func hcHost(hc *fakeHC) *CoreHost {
	return NewCoreHost(&herdrcore.Client{Socket: hc.sock})
}
