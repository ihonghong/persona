// Package classic drives the CLASSIC Herdr terminal-host cluster: the host.Herdr
// engine backed by internal/herdr.Client (the `herdr` CLI/server), as opposed to
// the Herdr-core runtime in the parent herdr package. It is the execution-domain
// half of the node's classic Herdr cluster; the node supplies the platform process
// scan, PID-namespace translation and a few shell/paste capabilities through
// injected ports, so this package never imports internal/node.
//
// The Host implements host.Host and its optional watch/launch/layout/stream
// interfaces. Named sibling sessions are tracked by Sessions; ids are qualified
// with "@<session>:" the same way the node historically wrote them.
//
//persona:layer application
package classic
