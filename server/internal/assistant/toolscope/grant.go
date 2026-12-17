package toolscope

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type request struct {
	Sources   []string `json:"sources"`
	Tools     []string `json:"tools"`
	ChatScope *struct {
		AllowedChats       []string `json:"allowed_chats"`
		ExcludeDirectChats *bool    `json:"exclude_direct_chats"`
	} `json:"chat_scope"`
}

var invalid = errors.New("read_scopes requires available read tools or sources and may only narrow the caller's access")

func valid(list []string) bool {
	if list != nil && (len(list) == 0 || len(list) > 128) {
		return false
	}
	for _, v := range list {
		if v == "" || len(v) > 256 || strings.TrimSpace(v) != v || strings.ContainsAny(v, "*\x00\r\n") {
			return false
		}
	}
	return true
}

func matches(sources []string, source string) bool {
	if len(sources) == 0 || slices.Contains(sources, source) {
		return true
	}
	kind, id, _ := strings.Cut(source, ":")
	if kind != "connector" {
		return false
	}
	// Group selectors cover the plain, CLI and open provider spellings.
	// Exact connector selectors never expand, and the grant pins each concrete ID.
	for _, selector := range sources {
		group, ok := strings.CutPrefix(selector, "group:")
		if ok && (id == group || id == group+"cli" || id == "open"+group) {
			return true
		}
	}
	return false
}

func (a Access) Grant(ctx context.Context, machine, session string, assistant bool, raw json.RawMessage) (*assistantwire.DelegatedReadScopes, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var req request
	if jsonv2.Unmarshal(raw, &req, jsonv2.RejectUnknownMembers(true)) != nil || !valid(req.Tools) || !valid(req.Sources) || len(req.Tools)+len(req.Sources) == 0 || a.provider == nil || a.store == nil || machine == "" || session == "" {
		return nil, invalid
	}
	for _, source := range req.Sources {
		kind, id, ok := strings.Cut(source, ":")
		if !ok || id == "" || (kind != "connector" && kind != "group" && kind != "ext") {
			return nil, invalid
		}
	}
	g := &assistantwire.DelegatedReadScopes{Bindings: map[string]string{}, ChatScope: assistantwire.ChatReadScope{ExcludeDirectChats: true}}
	if c := req.ChatScope; c != nil {
		if !valid(c.AllowedChats) || c.ExcludeDirectChats != nil && !*c.ExcludeDirectChats {
			return nil, invalid
		}
		g.ChatScope.AllowedChats = c.AllowedChats
	}
	var parent *assistantwire.DelegatedReadScopes
	if !assistant {
		parent = a.live(ctx, machine, session, 0)
		if parent == nil {
			return nil, invalid
		}
		g.ParentMachine, g.ParentSession = wireids.MachineID(machine), wireids.SessionID(session)
		if len(parent.ChatScope.AllowedChats) > 0 {
			if len(g.ChatScope.AllowedChats) == 0 {
				g.ChatScope.AllowedChats = parent.ChatScope.AllowedChats
			}
			g.ChatScope.AllowedChats = slices.DeleteFunc(g.ChatScope.AllowedChats, func(id string) bool { return !slices.Contains(parent.ChatScope.AllowedChats, id) })
			if len(g.ChatScope.AllowedChats) == 0 {
				return nil, invalid
			}
		}
	}
	visible, err := a.list(ctx, machine, session, assistant, false)
	if err != nil {
		return nil, invalid
	}
	offers := a.provider.ReadOffers(ctx)
	for _, t := range visible {
		name := t.Name
		offer, ok := offers[name]
		if !ok || g.Bindings[name] != "" || !matches(req.Sources, offer.Source) || len(req.Tools) > 0 && !slices.Contains(req.Tools, name) {
			continue
		}
		if parent != nil && parent.Bindings[name] != offer.Source || !a.allowed(ctx, machine, session, offer.Source) {
			continue
		}
		g.Bindings[name] = offer.Source
		g.Tools = append(g.Tools, name)
		if !slices.Contains(g.Sources, offer.Source) {
			g.Sources = append(g.Sources, offer.Source)
		}
	}
	if len(g.Tools) == 0 {
		return nil, invalid
	}
	slices.Sort(g.Tools)
	slices.Sort(g.Sources)
	return g, nil
}

func (a Access) Append(ctx context.Context, machine, session string, tools []proto.Tool) []proto.Tool {
	g := a.live(ctx, machine, session, 0)
	if g == nil {
		return tools
	}
	offers := a.provider.ReadOffers(ctx)
	for _, name := range g.Tools {
		if o, ok := offers[name]; ok && g.Bindings[name] == o.Source && !slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == name }) {
			tools = append(tools, o.Tool)
		}
	}
	return tools
}

// Hints never add an entry to the permitted catalog.
func (a Access) Hints(ctx context.Context, machine, session string, tools []proto.Tool, v assistantwire.ToolVisibilityDecision) []string {
	if a.provider == nil {
		return nil
	}
	var out []string
	for name, offer := range a.provider.ReadOffers(ctx) {
		if v.Allows(name) && a.allowed(ctx, machine, session, offer.Source) && !slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == name }) {
			out = append(out, assistantwire.ReadHint(name))
		}
	}
	slices.Sort(out)
	return out
}
