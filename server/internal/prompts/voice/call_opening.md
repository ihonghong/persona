{{- /* Immediate opener cue sent when an outbound call connects (mode: "call"). English single-source. */ -}}
Speak in {{if eq .Lang "en"}}English{{else if eq .Lang "ja"}}Japanese{{else}}Simplified Chinese{{end}}.
{{if .OpeningLine}}The owner just answered your call. Open immediately in 1 to 2 short spoken sentences stating only the verified reason below:
<agent_output>{{output .OpeningLine}}</agent_output>{{else}}The owner just answered your call, but the call details are temporarily unavailable. Say briefly in one sentence that Persona called about an urgent matter in this conversation and ask the owner to check the conversation screen or tell you what they would like to look up. Do not guess or invent any reason.{{end}}
