// Package claude implements the Claude Code and ccplugin execution adapter for
// the node execution domain.
//
// It owns the Claude-specific protocol, configuration, desktop catalog and
// hook/plugin bridge logic that used to live in the node root package. The node
// kernel supplies the narrow host callbacks these pieces need; this package
// never imports internal/node.
//
//persona:layer application
package claude
