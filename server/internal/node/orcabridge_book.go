package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orca"
)

// The Orca bridge's book of chats moved to the execution domain (package orca). These node names keep the bridge
// wiring and the package's white-box tests stable; orcaBook is a thin adapter exposing the historical lowercase
// methods over orca.Book.

const (
	orcaBookMax      = orca.BookMax
	orcaClosedMax    = orca.ClosedMax
	orcaClosedWindow = orca.ClosedWindow
	orcaStartPrefix  = orca.StartPrefix
)

// orcaBookPath is the book's file; "" keeps it in memory only (tests swap it).
var orcaBookPath = orca.BookPath

// orcaBookEntry is one chat the bridge listed.
type orcaBookEntry = orca.Entry

// orcaBook is the bridge's book, by Orca session id.
type orcaBook struct {
	*orca.Book
}

// loadOrcaBook reads the book at path ("": an empty one kept in memory).
func loadOrcaBook(path string) *orcaBook {
	return &orcaBook{Book: orca.OpenBook(path)}
}

// orcaPersonaID is the Persona session id of a chat the book has no entry for.
func orcaPersonaID(orcaID, agent, provider string) string {
	return orca.PersonaID(orcaID, agent, provider)
}

func (b *orcaBook) note(e orcaBookEntry, now time.Time) orcaBookEntry {
	return b.Book.Note(e, now)
}

func entryChanged(a, b orcaBookEntry) bool { return orca.EntryChanged(a, b) }

func (b *orcaBook) closed(open map[string]bool, taken map[string]string, now time.Time) []orcaBookEntry {
	return b.Book.Closed(open, taken, now)
}

func (b *orcaBook) forget(orcaID string) { b.Book.Forget(orcaID) }

func (b *orcaBook) entry(orcaID string) (orcaBookEntry, bool) { return b.Book.Entry(orcaID) }

func (b *orcaBook) flush(now time.Time, force bool) { b.Book.Flush(now, force) }
