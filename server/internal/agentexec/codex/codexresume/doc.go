// Package codexresume holds the node-free Codex resume/rewind cores: the
// launcher argument selection for a thread started outside Persona, the open
// rollout matching, the paginated thread/turns protocol reader (with the legacy
// thread/read fallback and page-repeat guard), and the native rewind target
// planning. The node package owns the live process and app-server reads and the
// resume/rewind orchestration (#33387, Wave 4).
//
//persona:layer library
package codexresume
