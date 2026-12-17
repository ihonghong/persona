// Package agyplan is a thin compatibility forwarder to the AGY plan codec
// owned by the execution domain (internal/agentexec/agy/agyplan). It keeps the
// long-lived node call sites that still import this path stable.
//
//persona:layer library
package agyplan
