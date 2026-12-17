// Package orcahost drives Orca desktop terminals over their local runtime socket.
//
//persona:layer application
package orcahost

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type Local interface {
	Processes(maxAge time.Duration) (map[string][]Process, error)
	ShellName(pid int) string
	Foreground(pid int) bool
	ProcessCwd(context.Context, int) string
	ResumeThread(pid int) (string, error)
	TerminalSize(context.Context, int) (int, int, error)
	ForgetOwner(key string)
	TypingPane(context.Context) string
	TaskWorkspace(context.Context) string
	BackendLaunch(context.Context) bool
	PasteGap(string) time.Duration
	WindowsShell() (string, error)
	DirectoryCommand(string, string) string
	Quote(string) string
	NewID() string
	RealPath(string) string
	Git(context.Context, string, ...string) (string, error)
	AddWorktree(context.Context, string, ...string) (string, error)
	WorktreeError(context.Context, string, ...i18n.Args) error
	ComposerRepo(context.Context, string) (proto.WorktreePrepare, error)
	CheckBranch(context.Context, string, string) error
	BranchExists(context.Context, string, string) bool
	Refusal(string, string, *orcawire.RefusalData) error
	Missing(error) error
}

type PinnedBox interface {
	Read(context.Context) (string, error)
	Type(context.Context, string) error
}
