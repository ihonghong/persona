package codexask

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Uncertain mirrors the node's sessionexec.Uncertain: a coded refusal already
// marked delivered:none passes through; anything else is wrapped as an rpc
// error whose data says delivered:unknown.
func Uncertain(err error) error {
	if err == nil {
		return nil
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" && deliveredOf(re) == "none" {
		return err
	}
	b, _ := json.Marshal(FirstUnconfirmedData{Delivered: "unknown"})
	return &rpc.Error{Message: err.Error(), Data: b}
}

func deliveredOf(e *rpc.Error) string {
	var d DeliveredNoneData
	_ = json.Unmarshal(e.Data, &d)
	return d.Delivered
}

// AnswerWaiting is the coded "answer cannot be delivered safely right now"
// refusal with the machine reason.
func AnswerWaiting(message, reason string) error {
	b, _ := json.Marshal(BusyAnswerData{Delivered: "none", Reason: reason})
	return &rpc.Error{Code: proto.CodexAnswerBusy, Message: message, Data: b}
}

// InterruptedAnswerUnconfirmed says an interrupt happened but the answer was
// not confirmed.
func InterruptedAnswerUnconfirmed() error {
	b, _ := json.Marshal(DeliveredNoneData{Delivered: "none"})
	return &rpc.Error{Code: proto.AnswerUnconfirmed,
		Message: "The Agent was interrupted, but did not confirm the answer. Check the conversation before trying again.",
		Data:    b}
}

// FirstUnconfirmed says the first message was typed but its thread did not
// appear: it may still arrive, so the message is not to be sent again.
func FirstUnconfirmed(message string) error {
	b, _ := json.Marshal(FirstUnconfirmedData{Delivered: "unknown"})
	return &rpc.Error{Code: "codex_first_unconfirmed", Message: message, Data: b}
}
