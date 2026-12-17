// Package agentjson names the dynamic JSON object shape exchanged with external
// Agent runtimes at protocol edges (ACP, MCP and vendor HTTP APIs).
//
// The schemas of those payloads are owned by the external runtime and change
// independently of Persona, so the bridges pass them through as JSON objects.
// Type-typed Persona wire payloads stay in the proto/wire packages; this alias
// is the single sanctioned untyped edge boundary for the execution domains.
//
//persona:layer library
package agentjson

// Object is a dynamic JSON object at an external Agent protocol edge. It is a
// type alias so values keep identical runtime type identity to map[string]any.
type Object = map[string]any

// Array is a dynamic JSON array at an external Agent protocol edge.
type Array = []any
