package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

const cursorAgent = "cursor"

const cursorProgram = "cursor-agent"

const originInbox = "inbox"

const codeNotFound = "not_found"

// truncatedCommandNoteRe matches the truncation suffix Persona appends to long commands.
var truncatedCommandNoteRe = lazyre.New(`\n…（已截断，共 [0-9]+ 字节）$`)

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func snippet(s string) string { return hooks.Snippet(s, 200) }

func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

func newUUID() string { return agentutil.NewUUID() }

func unwrapShell(cmd string) string {
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) != 1 {
		return cmd
	}
	w := segs[0].Words
	if len(w) == 3 && (w[1] == "-c" || w[1] == "-lc") {
		switch filepath.Base(w[0]) {
		case "sh", "bash", "zsh":
			return w[2]
		}
	}
	return cmd
}

// Read-only proof lives with the node inbox policy; the node composition root wires these
// narrow callbacks so the cursor adapter never imports node or constructs a Node stub.
var (
	PathAllowedProbe  func(home, arg, baseCwd string, recursive bool) bool
	LocalBashProbe    func(home, command, cwd, launchCwd string) bool
	LocalCommandProbe func(home, name string, args []string, cwd string, piped bool) bool
)

func pathAllowed(home, arg, baseCwd string, recursive bool) bool {
	return PathAllowedProbe != nil && PathAllowedProbe(home, arg, baseCwd, recursive)
}

func localBashReadOnly(home, command, cwd, launchCwd string) bool {
	return LocalBashProbe != nil && LocalBashProbe(home, command, cwd, launchCwd)
}

func localCommandAllowed(home, name string, args []string, cwd string, piped bool) bool {
	return LocalCommandProbe != nil && LocalCommandProbe(home, name, args, cwd, piped)
}

type ompItemsParams struct {
	AfterSeq  *int `json:"after_seq"`
	BeforeSeq int  `json:"before_seq"`
	Limit     int  `json:"limit"`
}

// diskItemsPage pages a disk-transcript item set with the session.items contract.
func diskItemsPage(items []proto.Item, lines int, history string, raw json.RawMessage) agentjson.Object {
	var p ompItemsParams
	_ = json.Unmarshal(raw, &p)
	if p.AfterSeq != nil {
		after := *p.AfterSeq
		var rest []proto.Item
		for _, it := range items {
			if it.Seq > after {
				rest = append(rest, it)
			}
		}
		page := rest
		cut := false
		if len(page) > 500 {
			k := 500
			for k < len(page) && page[k].Seq == page[k-1].Seq {
				k++
			}
			page = page[:k]
			cut = true
		}
		toSeq := lines
		if len(page) > 0 {
			toSeq = page[len(page)-1].Seq
		}
		return agentjson.Object{
			"items": page, "has_more": false, "more_after": cut,
			"history": history, "from_seq": after, "to_seq": toSeq,
		}
	}
	before := p.BeforeSeq
	var base []proto.Item
	for _, it := range items {
		if before <= 0 || it.Seq < before {
			base = append(base, it)
		}
	}
	limit := p.Limit
	if limit <= 0 || limit > 500 {
		limit = 80
	}
	start := max(0, len(base)-limit)
	for start > 0 && base[start].Seq == base[start-1].Seq {
		start--
	}
	page := base[start:]
	toSeq := lines
	if len(page) > 0 {
		toSeq = page[len(page)-1].Seq
	}
	return agentjson.Object{
		"items": page, "has_more": start > 0, "history": history, "to_seq": toSeq,
	}
}
