package tokenuse

// pi and its fork omp (Oh My Pi) keep a session as JSONL entries. The wire parsing of their usage lives in
// tokenuse/usageparse; these are the agent names the records and buckets carry.
const (
	Pi  = "pi"
	Omp = "omp"
)
