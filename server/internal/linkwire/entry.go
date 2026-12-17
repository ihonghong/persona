package linkwire

// Entry is a mesh member hub (an "entry hub") that can carry a computer's Persona Link to the hub when the computer
// cannot reach the hub directly (docs/operations/link.md "Entry hubs"). Persona Link opens an HTTP CONNECT through it
// to the hub's own TLS, which the member never terminates. The hub names its online public members in a computer's
// pairing link (via, via_fp) and in its endpoints updates.
type Entry struct {
	URL string `json:"url"` // https://host[:port]: the member's public TLS address
	// FP pins the member's TLS key (the base64url SHA-256 of its SubjectPublicKeyInfo); empty means the member is
	// checked against the system's CAs and its host name.
	FP string `json:"fp,omitempty"`
}

// MaxEntries is how many entry hubs a hub names and a computer keeps.
const MaxEntries = 4
