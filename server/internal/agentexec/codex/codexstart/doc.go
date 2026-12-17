// Package codexstart holds the node-free planning cores for starting a Codex
// thread: launcher argv to thread/start parameter translation, write-access
// verification against the app-server sandbox reply, model/effort support
// checks, the terminal paste-chip confirmation, the new-chat folder/slug plan
// and the bundled-CLI discovery used to seed a desktop chat. The node package
// owns the process, environment, cache and live connection orchestration and
// supplies narrow ports for the node-owned TOML and filesystem helpers
// (#33387, Wave 4).
//
//persona:layer library
package codexstart
