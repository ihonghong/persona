package nodeproto

const (
	ActionBatch       = "external_action_batch_v1"
	InspectBatch      = "assistant.gate.inspect_batch"
	DeliveryConfirmed = "assistant.gate.delivery_confirmed"
	ApproveBatch      = "assistant.gate.approve_batch"
)

func init() { Announced = append(Announced, ActionBatch) }
