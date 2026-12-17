AUDIENCE_REGISTER: {{.AudienceRegister}}
COLD_START: {{.ColdStart}}
CONVERSATION: {{if .IsGroup}}group{{if gt .RecipientCount 0}} ({{.RecipientCount}} recipients){{end}}{{else}}direct{{end}}
{{- if .GroupReviewRequired}}
GROUP_REVIEW_CONTRACT: required (purpose={{if .GroupReviewPurpose}}{{.GroupReviewPurpose}}{{else}}review{{end}}{{if gt .GroupReviewMembers 0}}, members={{.GroupReviewMembers}}{{end}})
{{- end}}
{{- if .Ask}}
ASK: {{.Ask}}
{{- end}}
{{- if .Slots}}

AUTHORIZED_SLOTS (preserve exact ⟦rN⟧ tokens):
{{- range .Slots}}
- {{.Placeholder}} | {{.Kind}} | {{.Label}}
{{- end}}
{{- end}}
{{- if .Snippets}}

CONTEXT_SNIPPETS (in-scope decoding reference only):
{{- range $i, $sn := .Snippets}}
{{inc $i}}. [{{$sn.Source}}] {{$sn.Text}}
{{- end}}
{{- end}}
{{- if .Shorthands}}

INTERNAL_SHORTHAND_TO_EXPAND (expand these internal shorthand terms into plain, clear wording using the provided context snippet rather than coining a new shorthand):
{{- range $i, $h := .Shorthands}}
{{inc $i}}. {{$h.Term}} -> {{$h.Snippet}}
{{- end}}
{{- end}}

DRAFT:
{{.Draft}}
