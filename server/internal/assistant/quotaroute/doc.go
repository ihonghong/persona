// Package quotaroute scores quota buckets for dispatch (docs/assistant/model-profiles.md "Quota routing",
// docs/extensions/extensions.md "The quota/1 document"). A usage source may describe its quota as pools of account
// buckets with rate-limit windows; this package checks and cuts such a document to size, derives the same shape from
// plain account windows when a source sends none, and turns each bucket into a state (ok, hot, blocked) and a routing
// score R from 0 to 100 that the tier chooser multiplies into a candidate's efficiency.
//
// Everything here is a pure function of its arguments, apart from QualityBook, which remembers when a candidate was
// last put on a quality hold. It names no provider, account or model of its own: every id, glob and threshold comes
// from the document or from Params.
//
//persona:layer library
package quotaroute
