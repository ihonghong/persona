// Package larkxdm admits allowlisted Lark private-DM guest requests before they reach the assistant.
//
//persona:layer application
package larkxdm

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
)

const (
	// Channel is the visitor-DM channel id; the neutral port owns the literal.
	Channel          = guestdm.Channel
	guestVersion     = 1
	modeOff          = "off"
	modeShadow       = "shadow"
	modeConfirm      = "all_confirm"
	modeAuto         = "auto"
	defaultHourly    = 8
	defaultDaily     = 30
	questionMax      = 2000
	answerMax        = 3000
	defaultIdleHours = 24
	guestBusy        = "guest_busy"
)

type config struct {
	enabled          bool
	mode             string
	senders          map[string]bool
	chats            map[string]bool
	projects         []string
	topics           []string
	memory           []string
	mainSummaries    []string
	ownerNote        string
	visitorRules     []visitorRule
	readonlyTools    bool
	fullSession      bool
	review           string
	reviewError      string
	reviewPrompt     string
	holdNotice       string
	hourly           int
	daily            int
	questionMax      int
	answerMax        int
	idleHours        int
	workspaceEnabled bool
	workspaceGrants  []workspaceGrant
}

// visitorRule is one sender+chat-specific rules text. An empty Chat matches every direct chat of that sender.
type visitorRule struct {
	Sender string `json:"sender_id"`
	Chat   string `json:"chat_id"`
	Rules  string `json:"rules"`
}

type descriptor struct {
	Version   int    `json:"version"`
	SenderID  string `json:"sender_id"`
	ChatID    string `json:"chat_id"`
	Trigger   string `json:"trigger"`
	RequestID string `json:"request_id"`
}

type message struct {
	ID       string            `json:"id"`
	Text     string            `json:"text"`
	ChatID   string            `json:"chat_id"`
	ChatKind string            `json:"chat_kind"`
	Owner    *bool             `json:"owner"`
	Guest    *descriptor       `json:"guest"`
	Context  string            `json:"context"`
	Quote    string            `json:"quote"`
	Forward  string            `json:"forward"`
	Thread   string            `json:"thread"`
	Topic    string            `json:"topic"`
	Images   []json.RawMessage `json:"images"`
	Files    []json.RawMessage `json:"files"`
}

// Host is the manager surface needed by admission and hand-over. It is the
// neutral guestdm port, aliased so this component's call sites and tests keep
// their package-local name.
type Host = guestdm.Host

// Service owns process-local duplicate, busy and rate-limit state.
type Service struct {
	mu        sync.Mutex
	seen      map[string]time.Time
	hours     map[string][]time.Time
	days      map[string][]time.Time
	running   map[string]bool
	workspace map[context.Context]context.CancelFunc
}

// HasGuestMarker selects the separate path before ordinary owner receive can reject or accept it.
func HasGuestMarker(raw json.RawMessage) bool {
	var in struct {
		Message struct {
			Guest json.RawMessage `json:"guest"`
		} `json:"message"`
	}
	return json.Unmarshal(raw, &in) == nil && len(in.Message.Guest) > 0 && string(in.Message.Guest) != "null"
}
