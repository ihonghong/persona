package codexhome

// OwnerThread is one indexed registry thread the owner scan considered.
type OwnerThread struct {
	home   string
	thread string
	path   string
}

// NewOwnerThread builds one owner-scan evidence row.
func NewOwnerThread(home, thread, path string) OwnerThread {
	return OwnerThread{home: home, thread: thread, path: path}
}

// HerdrOwnerFacts are the lock-captured facts for a raw Herdr/Core pane home
// resolution. The node gathers them from its registry under the registry lock.
type HerdrOwnerFacts struct {
	paneHome string // r.byPane[paneID], when the process identified the home

	boundThreadHome string // r.threads[bound].home
	boundThreadOK   bool   // the bound id is a registry thread
	boundUsable     bool   // it has a path or is already the raw thread id

	reportedMatches []OwnerThread // threads matching reported with a non-empty path

	multiHome  bool // more than one configured Codex home
	titleNamed bool // the pane title parses as a named thread title

	defaultHome string
}

// NewHerdrOwnerFacts builds the owner facts.
func NewHerdrOwnerFacts(
	paneHome string,
	boundThreadHome string,
	boundThreadOK, boundUsable bool,
	reportedMatches []OwnerThread,
	multiHome, titleNamed bool,
	defaultHome string,
) HerdrOwnerFacts {
	return HerdrOwnerFacts{
		paneHome: paneHome, boundThreadHome: boundThreadHome, boundThreadOK: boundThreadOK,
		boundUsable: boundUsable, reportedMatches: reportedMatches,
		multiHome: multiHome, titleNamed: titleNamed, defaultHome: defaultHome,
	}
}

// OwnerDecision is the resolved home and whether the evidence verifies it.
// verified=false means the node must revalidate the indexed file before binding.
type OwnerDecision struct {
	home     string
	verified bool
}

// NewOwnerDecision builds an owner decision.
func NewOwnerDecision(home string, verified bool) OwnerDecision {
	return OwnerDecision{home: home, verified: verified}
}

// Home returns the resolved home.
func (d OwnerDecision) Home() string { return d.home }

// Verified reports whether the home is verified by direct process evidence.
func (d OwnerDecision) Verified() bool { return d.verified }

// ResolveHerdrOwner applies the raw-pane home precedence: the pane map wins,
// then a bound registry thread, then unique reported-thread evidence (which is
// only a claim until the file is revalidated), then the ambiguity guard for a
// named title across homes, and finally the default home.
func ResolveHerdrOwner(f HerdrOwnerFacts) OwnerDecision {
	if f.paneHome != "" {
		return NewOwnerDecision(f.paneHome, true)
	}
	if f.boundThreadOK && f.boundUsable {
		return NewOwnerDecision(f.boundThreadHome, true)
	}
	var home string
	for _, t := range f.reportedMatches {
		if home != "" && home != t.home {
			// The same reported thread id is indexed in two homes: no unique owner.
			return NewOwnerDecision("", false)
		}
		home = t.home
	}
	if home != "" {
		return NewOwnerDecision(home, false) // revalidate the indexed file before binding
	}
	if f.multiHome && f.titleNamed {
		return NewOwnerDecision("", false) // the same title may be present in more than one home
	}
	return NewOwnerDecision(f.defaultHome, false)
}

// RewriteCandidate reports whether a reported/bound public id differs from the
// home's canonical public id, which makes a fork/rewrite candidate worth
// following. The cache's fork-parent index is consulted by the node port before
// this pure comparison.
func RewriteCandidate(publicID, hook, bound string) bool {
	return hook != "" && hook != publicID || bound != "" && bound != publicID
}
