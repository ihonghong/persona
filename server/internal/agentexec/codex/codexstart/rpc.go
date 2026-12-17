package codexstart

import "encoding/json"

// Reply is a decoded JSON-RPC response matched to the request id. The zero
// value is not a valid reply; use ParseReply.
type Reply struct {
	result  json.RawMessage
	hasErr  bool
	code    int
	message string
}

// ParseReply decodes one JSON-RPC line and reports whether it answers wantID.
// Malformed lines, notifications and responses to other ids yield ok=false.
func ParseReply(line []byte, wantID int) (Reply, bool) {
	var m struct {
		ID     *int            `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &m) != nil || m.ID == nil || *m.ID != wantID {
		return Reply{}, false
	}
	r := Reply{result: m.Result}
	if m.Error != nil {
		r.hasErr = true
		r.code = m.Error.Code
		r.message = m.Error.Message
	}
	return r, true
}

// IsError reports whether the reply carries a JSON-RPC error object.
func (r Reply) IsError() bool { return r.hasErr }

// Code returns the JSON-RPC error code (0 when there was no error).
func (r Reply) Code() int { return r.code }

// Message returns the JSON-RPC error message.
func (r Reply) Message() string { return r.message }

// DecodeResult unmarshals the successful result into into.
func (r Reply) DecodeResult(into any) error {
	return json.Unmarshal(r.result, into)
}
