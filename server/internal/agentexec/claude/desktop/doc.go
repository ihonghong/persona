// Package desktop parses the Claude Desktop app's native session catalog and
// applies its sidebar folding, side-session linking and project placement to
// Persona session rows. It is a leaf of the agent execution domain and never
// imports internal/node; the node kernel owns the attend/unread store and the
// test-overridable directory/platform hooks.
//
//persona:layer application
package desktop
