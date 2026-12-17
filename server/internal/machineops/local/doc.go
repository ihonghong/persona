// Package local runs machine operations on the computer this process is running on.
//
// It holds the write, service, process and identity helpers that previously lived in the
// node root package. Every function is a standalone local operation: it neither reads
// node session state nor imports the node, node command or management packages, so the
// node delegates to it through thin RPC handlers.
//
//persona:layer application
package local
