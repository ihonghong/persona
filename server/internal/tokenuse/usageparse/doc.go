// Package usageparse is the adapter that reads the usage records agents write as JSON and JSONL — Claude Code,
// Codex and Traex, Agy, pi and its fork omp, and Opencode rows — into the tokenuse core model. It owns the
// encoding/json and time conversions and the SWAR fast scanner; the core stays free of those dependencies.
//
//persona:layer adapter
package usageparse
