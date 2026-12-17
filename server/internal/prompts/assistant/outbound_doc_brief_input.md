AUDIENCE_REGISTER: {{.AudienceRegister}}
{{- if .DocTitle}}
DOC_TITLE: {{.DocTitle}}
{{- end}}
{{- if .Ask}}
ASK: {{.Ask}}
{{- end}}
TRUNCATED: {{.Truncated}}
{{- if or .FlaggedBareIDs .UndefinedCodenames .HasMissingRationale .StaleAgentDoc}}

PRECHECK_CONSTRAINTS:
{{- if .FlaggedBareIDs}}
- Translate bare numeric IDs ({{join .FlaggedBareIDs ", "}}) into plain business names in Section 1; do not open with raw numeric IDs.
{{- end}}
{{- if .UndefinedCodenames}}
- Explain or replace undefined internal codenames ({{join .UndefinedCodenames ", "}}) using plain business wording grounded in the document or context snippets rather than repeating opaque codenames.
{{- end}}
{{- if .HasMissingRationale}}
- One or more pending decisions in the draft lack explicit rationale or trade-offs; do NOT fabricate missing rationale—note explicitly where rationale or cost of wrong choice is missing from the draft.
{{- end}}
{{- if .StaleAgentDoc}}
- Local write records show this agent-drafted document has not been updated for over a week; note in Section 2 that current status should be verified before sign-off without introducing ungrounded dates.
{{- end}}
{{- end}}
{{- if .Snippets}}

CONTEXT_SNIPPETS (in-scope decoding reference only):
{{- range $i, $sn := .Snippets}}
{{inc $i}}. [{{$sn.Source}}] {{$sn.Text}}
{{- end}}
{{- end}}

DOCUMENT_EXCERPT:
{{.DocExcerpt}}
