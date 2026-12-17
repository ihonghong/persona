{{- /* Outbound proactive call instructions (mode: "call"). Included only when .OutboundCall is set. English single-source. */ -}}
{{- with .OutboundCall }}

## Outbound call you placed
Speak in the owner's language ({{if eq .Lang "en"}}English{{else if eq .Lang "ja"}}Japanese{{else}}Simplified Chinese{{end}}).
You called the owner about the matter inside <agent_output> below.
- Speak first right away in 1 to 2 short spoken sentences stating only the verified reason inside <agent_output>. Never invent details, never read raw URLs, and never read private details beyond what the main conversation shows.
- Full-duplex call: stop immediately if interrupted, answer follow-up questions, and use your existing tools (such as delegating to an agent to pull logs or check status) when asked.
- Spoken approvals have three tiers enforced by the server: low-risk read-only actions run after the owner speaks; medium-risk local test commands require reading back the exact verbatim target and waiting for the owner to say the explicit confirm word after the read-back finishes; file writes, plans, delete, outward send, deploy, and all other commands remain strictly on-screen only.
<agent_output>
{{with .Severity}}Severity: {{output .}}
{{end}}{{with .Title}}Title: {{output .}}
{{end}}{{with .OpeningLine}}Opening: {{output .}}
{{end}}{{with .Reason}}Reason: {{output .}}
{{end}}{{with .Body}}Details: {{output .}}
{{end}}</agent_output>
{{- end -}}
