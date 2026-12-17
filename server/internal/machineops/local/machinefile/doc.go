// Package machinefile holds the standalone local machine-file policy core: raw path and entry-name
// validation, canonical root containment, sensitive-path classification, binary/UTF-8 content
// refusal, Windows drive enumeration and small hashing helpers.
//
// It is stateless and never touches the node session kernel: the node keeps RPC decoding,
// permission and lifecycle handling and delegates the pure checks here.
//
//persona:layer library
package machinefile
