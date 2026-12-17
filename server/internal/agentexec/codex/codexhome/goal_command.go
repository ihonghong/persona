package codexhome

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// GoalCommandProof is the rollout evidence that proved a pause/resume command:
// the byte offset the read began at and the digest of the matching update.
type GoalCommandProof struct {
	offset int64
	digest string
}

// NewGoalCommandProof builds a command proof.
func NewGoalCommandProof(offset int64, digest string) GoalCommandProof {
	return GoalCommandProof{offset: offset, digest: digest}
}

// Offset is the rollout byte offset the confirmation read started from.
func (p GoalCommandProof) Offset() int64 { return p.offset }

// Digest is the sha256 of the matching goal update line.
func (p GoalCommandProof) Digest() string { return p.digest }

// GoalCommandPorts are the node capabilities TypeGoalCommand needs: the typing
// lock, pane readiness, the prompt send and the input tracker.
type GoalCommandPorts struct {
	tryWrite   func(id string) (unlock func(), ok bool)
	checkReady func(ctx context.Context, pane string) error
	prompt     func(ctx context.Context, pane, cmd string) error
	typed      func(pane, cmd string)
	uncertain  func(err error) error

	confirmWait time.Duration
	step        time.Duration
}

// NewGoalCommandPorts builds the terminal goal-command ports.
func NewGoalCommandPorts(
	tryWrite func(id string) (unlock func(), ok bool),
	checkReady func(ctx context.Context, pane string) error,
	prompt func(ctx context.Context, pane, cmd string) error,
	typed func(pane, cmd string),
	uncertain func(err error) error,
	confirmWait, step time.Duration,
) GoalCommandPorts {
	return GoalCommandPorts{
		tryWrite: tryWrite, checkReady: checkReady, prompt: prompt, typed: typed,
		uncertain: uncertain, confirmWait: confirmWait, step: step,
	}
}

// TypeGoalCommand types a status-only /goal pause/resume command into the
// terminal fallback and waits for the rollout update that proves it landed. It
// returns the rollout proof. Lock, screen readiness and process/host calls stay
// in node; this owns the bounded confirmation poll.
func TypeGoalCommand(ctx context.Context, id, pane, path, cmd, status string, p GoalCommandPorts) (GoalCommandProof, error) {
	if host.ParsePane(pane).Kind == host.Botmux {
		return GoalCommandProof{}, errors.New("the terminal cannot be read or typed into")
	}
	unlock, ok := p.tryWrite(id)
	if !ok {
		return GoalCommandProof{}, errors.New("another message is being typed")
	}
	defer unlock()
	if err := p.checkReady(ctx, pane); err != nil {
		return GoalCommandProof{}, err
	}
	before, err := os.Stat(path)
	if err != nil {
		return GoalCommandProof{}, err
	}
	typedAt := time.Now()
	if err := p.prompt(ctx, pane, cmd); err != nil {
		return GoalCommandProof{}, err
	}
	wait, cancel := context.WithTimeout(ctx, p.confirmWait)
	defer cancel()
	tick := time.NewTicker(p.step)
	defer tick.Stop()
	for {
		update, err := LatestGoalUpdate(path, before.Size())
		if err == nil && GoalUpdateMatches(update, status, typedAt) {
			p.typed(pane, cmd)
			return NewGoalCommandProof(before.Size(), update.Digest()), nil
		}
		if wait.Err() != nil {
			return GoalCommandProof{}, p.uncertain(wait.Err())
		}
		select {
		case <-wait.Done():
		case <-tick.C:
		}
	}
}
