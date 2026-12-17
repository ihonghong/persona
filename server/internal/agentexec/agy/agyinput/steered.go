// Package agyinput reads the Antigravity companion's persisted steered-input markers.
//
//persona:layer library
package agyinput

import (
	"encoding/json"
	"os"
)

// SteeredFileName is the companion's bounded list of mid-turn steered explicit inputs.
const SteeredFileName = ".persona-steered-inputs"

const (
	maxSteeredBytes   = 1 << 20
	maxSteeredEntries = 512
)

type steeredEntry struct {
	ordinal     int
	text        string
	clientMsgID string
}

// Steered matches explicit inputs the companion steered into a running turn.
type Steered struct {
	entries []steeredEntry
}

// StatSteered returns the steered-input file's regular-file info for cache invalidation, or nil when absent or unsafe.
func StatSteered(root *os.Root) os.FileInfo {
	if root == nil {
		return nil
	}
	info, err := root.Lstat(SteeredFileName)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

// ReadSteered loads the companion's steered-input list from an already-rooted conversation directory.
func ReadSteered(root *os.Root) *Steered {
	if root == nil {
		return nil
	}
	info := StatSteered(root)
	if info == nil || info.Size() <= 0 || info.Size() > maxSteeredBytes {
		return nil
	}
	raw, err := root.ReadFile(SteeredFileName)
	if err != nil || len(raw) == 0 || len(raw) > maxSteeredBytes {
		return nil
	}
	var list []struct {
		Ordinal     *int   `json:"ordinal"`
		Text        string `json:"text"`
		ClientMsgID string `json:"clientMsgId"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	entries := make([]steeredEntry, 0, len(list))
	for _, item := range list {
		if item.Ordinal == nil || *item.Ordinal <= 0 {
			continue
		}
		entries = append(entries, steeredEntry{ordinal: *item.Ordinal, text: item.Text, clientMsgID: item.ClientMsgID})
	}
	if len(entries) > maxSteeredEntries {
		entries = entries[len(entries)-maxSteeredEntries:]
	}
	if len(entries) == 0 {
		return nil
	}
	return &Steered{entries: entries}
}

// Matches reports whether an explicit input ordinal, comparable prompt text or client message id is marked steered.
func (s *Steered) Matches(ordinal int, text, clientMsgID string) bool {
	if s == nil {
		return false
	}
	for _, entry := range s.entries {
		if clientMsgID != "" && entry.clientMsgID != "" && entry.clientMsgID == clientMsgID {
			return true
		}
		if entry.ordinal == ordinal && entry.text == text {
			return true
		}
	}
	return false
}
