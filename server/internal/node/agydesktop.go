package node

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/proto"
)

// Antigravity Desktop companion rows (integrations/antigravity/lib/desktop.js, session_id "desktop-agy-<uuid>").
// Desktop conversations created outside a workspace folder or spawned as subagents frequently arrive from the
// desktop language server with no workspace URI (cwd == "") and no summary (title collapsing to "Antigravity" or
// "Antigravity Desktop"). Enrich those rows on the node side from the desktop brain's stat-cached transcript
// metadata, parent session inheritance, and safe fallbacks without overwriting explicit user/companion metadata.

const (
	agyDesktopRuntimeID = "antigravity-desktop"
	agyDesktopPrefix    = "desktop-agy-"
	agyDesktopStandIn   = "Antigravity Desktop"
)

func isAgyDesktopRow(s proto.Session) bool {
	return s.Agent == agyDesktopRuntimeID ||
		s.SourceInstanceID == agyDesktopRuntimeID ||
		strings.HasPrefix(s.SessionID, agyDesktopPrefix)
}

func agyDesktopConversation(sessionID string) (string, bool) {
	conv, ok := strings.CutPrefix(sessionID, agyDesktopPrefix)
	if !ok || !uuidRe.MatchString(conv) {
		return "", false
	}
	return conv, true
}

// agyDesktopStandInTitle reports whether s.Title is empty or a generic stand-in rather than a conversation title.
func agyDesktopStandInTitle(s proto.Session) bool {
	t := strings.TrimSpace(s.Title)
	if t == "" || t == agyStandIn || t == agyDesktopStandIn {
		return true
	}
	if s.AgentLabel != "" && t == strings.TrimSpace(s.AgentLabel) {
		return true
	}
	return s.Cwd != "" && t == filepath.Base(s.Cwd)
}

// enrichAgyDesktopSession backfills missing cwd, space metadata, stand-in titles, and context windows for
// Antigravity Desktop runtime rows. Manual titles and non-stand-in titles are always preserved.
func (n *Node) enrichAgyDesktopSession(s *proto.Session, runtimeRows []proto.Session) {
	if s == nil {
		return
	}
	conversation, hasConv := agyDesktopConversation(s.SessionID)
	needCwd := s.Cwd == ""
	needTitle := !s.TitleManual && agyDesktopStandInTitle(*s)
	needMeta := needCwd || needTitle || agysubagent.DesktopNeedsParent(*s) ||
		s.UpdatedAt.IsZero() || (s.ContextTokens > 0 && s.ContextBreakdown() == nil)

	var meta agySessionMeta
	var hasMeta bool
	if hasConv && needMeta {
		meta, hasMeta = n.agyDesktopTranscriptMeta(conversation)
	}

	if hasMeta {
		agysubagent.ApplyDesktopParent(s, conversation, meta.ParentID(), agyDesktopPrefix)
	}

	if needCwd {
		if hasMeta && meta.Cwd() != "" {
			s.Cwd = meta.Cwd()
		} else if hasMeta && meta.ParentID() != "" {
			s.Cwd = n.agyDesktopParentCwd(meta.ParentID(), runtimeRows)
		}
		if s.Cwd == "" && n.home != "" && n.sessionScope == nil {
			s.Cwd = n.home
		}
	}

	if s.Cwd != "" {
		if s.SpaceID == "" {
			s.SpaceID = s.Cwd
		}
		if s.SpaceName == "" {
			s.SpaceName = filepath.Base(s.Cwd)
		}
	}

	if needTitle {
		if title := agyDesktopFallbackTitle(s, meta, hasMeta); title != "" {
			s.Title = title
			s.TitleManual = false
			s.TitleSource = proto.TitleSourcePrompt
		} else if strings.TrimSpace(s.Title) == "" && s.Cwd != "" {
			s.Title = filepath.Base(s.Cwd)
		}
	}

	n.resolveAgyDesktopContext(s, meta, hasMeta)
}

func (n *Node) agyDesktopParentCwd(parentID string, runtimeRows []proto.Session) string {
	parentSID := agyDesktopPrefix + parentID
	for i := range runtimeRows {
		if strings.EqualFold(runtimeRows[i].SessionID, parentSID) && runtimeRows[i].Cwd != "" {
			return runtimeRows[i].Cwd
		}
	}
	if parentMeta, ok := n.agyDesktopTranscriptMeta(parentID); ok && parentMeta.Cwd() != "" {
		return parentMeta.Cwd()
	}
	return ""
}

func agyDesktopFallbackTitle(s *proto.Session, meta agySessionMeta, hasMeta bool) string {
	if hasMeta {
		if title := promptTitle(meta.First()); title != "" {
			return title
		}
		if title := promptTitle(meta.SystemPrompt()); title != "" {
			return title
		}
	}
	if s.LastText != "" {
		if title := promptTitle(s.LastText); title != "" {
			return title
		}
	}
	return ""
}

func (n *Node) resolveAgyDesktopContext(s *proto.Session, meta agySessionMeta, hasMeta bool) {
	if s.ContextTokens > 0 && s.ContextWindow <= 0 {
		s.ContextWindow = proto.Tokens32(n.agyContextWindowFor(s, s.Model, 0, int(s.ContextTokens)))
	}
	if s.UpdatedAt.IsZero() && hasMeta && !meta.ModTime().IsZero() {
		s.UpdatedAt = meta.ModTime()
	}
	if bd := s.ContextBreakdown(); bd != nil && (bd.Source == proto.ContextBreakdownExact || s.ContextTokens > 0) {
		fillBreakdownDerived(s, bd, 0)
		return
	}
	s.SetContextBreakdown(nil)
	if s.ContextTokens <= 0 || !hasMeta {
		return
	}
	if proto.Tokens32(meta.ContextTokens()) == s.ContextTokens &&
		(s.OutputTokensValue() == 0 || int32(meta.OutputTokens()) == s.OutputTokensValue()) {
		setAgyContextBreakdown(s, meta.ContextStats())
	}
}
