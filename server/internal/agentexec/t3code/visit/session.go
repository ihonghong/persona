// Package t3codevisit tells T3 Code that a thread was seen in Persona, and issues and revokes the sessions the node
// signs in to T3 Code with from its command line.
//
// # Seen in Persona
//
// T3 Code keeps a read mark of its own for each thread: a watermark (lastVisitedAt), a thread being Done there while
// its latest run ended after it. A runtime that keeps such a mark says so (caps.seen, docs/integrations/runtimes.md)
// and is told session.seen when a session of its was seen in Persona, so the session is not unread in its own app
// either. T3 Code's mark moves with its thread.visit command, which its desktop, web and phone clients send while a
// thread is on screen. Neither its MCP tools nor its command line send one (T3 Code 0.1.11), so a Visitor sends it
// where those clients do: on the server's RPC socket (/ws), one request and its answer on a connection of its own.
//
// The socket takes the session of an ordinary client, not the MCP client session the bridge reads with (subject
// mcp-client, which /ws refuses). So a Visitor issues one with the t3 command line, as the bridge issues that one:
// reading and operating orchestration, labelled so its owner can tell it apart in T3 Code's Settings › Sharing &
// access, and short-lived. It is issued with the first visit, kept in memory and used for the visits of the next
// minutes (a list marked read sends many at once), replaced when it is old or T3 Code refuses it, and revoked when it
// is replaced and when the bridge stops. A socket that refuses the one issued in its place too takes none of the
// bridge's: that one is revoked as well, and no other is issued for a while.
//
// A visit says the thread was seen now. It does not say the thread was opened (T3 Code's own clients say that for
// their recent threads), and changes nothing else about the thread. It is best effort: one that fails is the caller's
// to report, and the thread stays Done in T3 Code until it is seen there.
//
//persona:layer library
package t3codevisit

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Run is the t3 command line: its standard input and arguments, and what it printed.
type Run func(ctx context.Context, stdin string, args ...string) ([]byte, error)

// ErrNoSession is `t3 auth session issue` answering without a session.
var ErrNoSession = errors.New("t3 auth session issue gave no session")

// Issue issues a session with the t3 command line, reading and operating orchestration, and answers its id (Revoke)
// and its token. subject is the kind of client ("" an ordinary one; mcp-client is the only kind /mcp takes), label
// what T3 Code's Settings › Sharing & access lists it as, ttl how long it lasts when nobody revokes it.
func Issue(ctx context.Context, run Run, subject, label, ttl string) (id, token string, err error) {
	args := []string{"auth", "session", "issue"}
	if subject != "" {
		args = append(args, "--subject", subject)
	}
	args = append(args, "--scope", "orchestration:read", "--scope", "orchestration:operate",
		"--label", label, "--ttl", ttl, "--json")
	out, err := run(ctx, "", args...)
	if err != nil {
		return "", "", err
	}
	var s struct {
		SessionID string `json:"sessionId"`
		Token     string `json:"token"`
	}
	if err := json.Unmarshal(out, &s); err != nil || s.Token == "" || s.SessionID == "" {
		return "", "", ErrNoSession
	}
	return s.SessionID, s.Token, nil
}

// Revoke revokes session id, on a context of its own: the one it was used under may be over already. A failure is
// said to logf; the session then lasts until its ttl.
func Revoke(run Run, id string, logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(context.Background(), revokeWithin)
	defer cancel()
	if err := revoke(ctx, run, id); err != nil {
		logf("t3code bridge: revoking its session: %v", err)
	}
}

// revokeWithin is how long a revoke on a context of its own may take.
const revokeWithin = 15 * time.Second

func revoke(ctx context.Context, run Run, id string) error {
	_, err := run(ctx, "", "auth", "session", "revoke", id)
	return err
}
