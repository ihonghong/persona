package proto

// FeatureActionBatch advertises the Assistant proposal tool. A machine must
// separately advertise nodeproto.ActionBatch before it can receive approvals.
const FeatureActionBatch = "external_action_batch_v1"

func init() { Features = append(Features, FeatureActionBatch) }
