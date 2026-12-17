// Package integration holds the triagepace tests that drive the assistant's Inbox (triage, admission and the recheck)
// through the assistant package's own surface, with a model that counts its calls and the pacing's fake clock. They
// live here, not in triagepace, so building triagepace's own tests does not compile the assistant package.
//
//persona:layer testkit
package integration
