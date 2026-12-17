package prompts

// OutboundComposeSystem configures the pure-English system prompt for stateless outbound message
// composition (assistant/outbound_compose).
type OutboundComposeSystem struct {
	Executive           bool   // true for executive/management register; false for colleague engineer register
	GroupReviewRequired bool   // true when the Group Review Contract applies (group with >= 5 recipients and review/signoff purpose)
	GroupReviewPurpose  string // "review" or "signoff" when GroupReviewRequired is true
}

// OutboundComposeSlot is one authorized placeholder entry rendered into the composer user input.
type OutboundComposeSlot struct {
	Placeholder string // exact ⟦rN⟧ placeholder token
	Kind        string // slot kind label (mention, link, entity_ref)
	Label       string // sanitized display label
}

// OutboundComposeSnippet is one privacy-filtered decoding snippet rendered into the composer user input.
type OutboundComposeSnippet struct {
	Source string
	Text   string
}

// OutboundComposeShorthand is one detected internal shorthand term paired with its in-scope snippet.
type OutboundComposeShorthand struct {
	Term    string
	Snippet string
}

// OutboundComposeInput holds the typed, privacy-filtered fields rendered into the outbound
// composer user payload (assistant/outbound_compose_input).
type OutboundComposeInput struct {
	AudienceRegister    string
	ColdStart           bool
	IsGroup             bool
	RecipientCount      int
	GroupReviewRequired bool
	GroupReviewPurpose  string
	GroupReviewMembers  int
	Ask                 string
	Slots               []OutboundComposeSlot
	Snippets            []OutboundComposeSnippet
	Shorthands          []OutboundComposeShorthand
	Draft               string
}

// RenderOutboundComposeSystem renders the pure-English system prompt for stateless outbound
// message composition.
func RenderOutboundComposeSystem(d OutboundComposeSystem) string {
	return render("assistant/outbound_compose", d)
}

// RenderOutboundComposeInput renders the tightly scoped user payload for stateless outbound
// message composition.
func RenderOutboundComposeInput(d OutboundComposeInput) string {
	return render("assistant/outbound_compose_input", d)
}
