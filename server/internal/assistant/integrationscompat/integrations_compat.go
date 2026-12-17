// Package integrationscompat keeps channel-settings compatibility helpers that
// older channel editors still rely on. The retired integrations v2 boolean and
// its write check were removed with the protocol 2 floor
// (assistant.integrations-v2-boolean / assistant.expected-integrations-v2); the
// remaining revision helper is pure.
//
//persona:layer library
package integrationscompat

import "encoding/json"

func ChannelExpectedRevision(raw json.RawMessage, snapshot string) (string, error) {
	if raw == nil {
		// Older editors use the snapshot captured before request decoding.
		return snapshot, nil
	}
	var revision string
	err := json.Unmarshal(raw, &revision)
	return revision, err
}
