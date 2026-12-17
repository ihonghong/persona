// Package light reads and supervises the lightweight external companion
// adapters (Pi, OMP, Kiro, OpenCode and Paseo) without depending on the node
// kernel. It owns their offline session-file parsing, catalogs, transcript
// mapping, provider payloads and local companion process helpers; the node
// keeps thin lifecycle and RPC delegation shims over it.
//
//persona:layer application
package light
