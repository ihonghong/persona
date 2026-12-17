// Package outboundcomposeadapt bridges Persona's stateless outbound composer library
// (internal/outboundcompose) to the assistant's runtime: model slot resolution
// (model_config.outbound.compose), local zero-RPC Context Pack assembly (Todo notes, local KB
// project memory/summary/log, and 14-day same-chat human history minus Agent sends), bounded
// background shadow execution, async decoupled card publication, and anonymous telemetry logging.
//
//persona:layer application
package outboundcomposeadapt
