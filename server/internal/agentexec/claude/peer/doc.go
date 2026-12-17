// Package peer implements the Claude Code cross-session peer inbox wire: the
// JSON line protocol, envelope/voice rendering, local socket/named-pipe dial
// and the transcript confirmation/hold scanning.
//
// It is a leaf of the agent execution domain. It never imports internal/node:
// the node kernel supplies the narrow process identity and caller context and
// keeps the owner-delivery decision.
//
//persona:layer application
package peer
