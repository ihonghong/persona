package wire

import (
	"context"
	"time"
)

// InboxIO binds a poll to the same account, cache and cursor store as the other reads.
type InboxIO struct {
	Include      func(repo, kind string) bool
	Account      func(context.Context) string
	RatesLow     func() bool
	PauseLeft    func() time.Duration
	AvatarRef    func(context.Context, string, string) string
	PreviousLast func(context.Context, string) string
	SaveCursors  func(context.Context, map[string]MessageRecord, uint64, time.Time) error
	MaxDetails   int
	CIRecheck    time.Duration
}

type CommitOID string
type MessageID string
type NotificationID string

// InboxThing contains the GitHub fields used by both direct and subscription reads.
type InboxThing struct {
	Thread                                 string
	Kind                                   InboxKind
	Label, Title, Sender, Preview, Context string
	At                                     time.Time
	HeadOID                                CommitOID
	Last, LegacyLast, URL                  string
	ThreadState                            ThreadState
	ReplyTo                                string
	CanReply                               bool
	Avatar, Tier, Why, Done                string
	Read                                   bool
	Tags                                   []Tag
}

type Tag struct {
	Key, Value, Name string
}

type Notification struct {
	ID        NotificationID `json:"id"`
	Reason    string         `json:"reason"`
	UpdatedAt time.Time      `json:"updated_at"`
	Subject   struct {
		Title string      `json:"title"`
		URL   string      `json:"url"`
		Type  SubjectType `json:"type"`
	} `json:"subject"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
		Owner    User   `json:"owner"` // an organisation or a person: the row's picture when no one else moved (rowAvatar)
	} `json:"repository"`
}

type MessageHead struct {
	At  time.Time   `json:"at"`
	IDs []MessageID `json:"ids"`
}

type MessageRecord struct {
	Last string    `json:"last"`
	Seen time.Time `json:"seen"`
}
