// Package outboundcompose implements Persona's Phase 1 v2 stateless outbound communication composer,
// snippet-level PrivacyScope-filtered Context Pack builder, source-diff agent dialect detector
// (A \ H \ L), 5-minute sliding-window circuit breaker, and strictly anonymous telemetry types.
//
// The package is a pure leaf library (stdlib + visiblewrite + prompts) with zero LLM SDK coupling, zero
// network RPCs, zero exported record fields, and zero hardcoded vendor or dialect blacklists.
//
//persona:layer library
package outboundcompose
