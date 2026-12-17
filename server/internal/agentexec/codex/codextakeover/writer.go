package codextakeover

// Writer identifies one Codex rollout writer process by its PID and the
// process start mark the node captured (procStartMark). The start mark makes a
// reused PID refuse the takeover instead of signalling an unrelated process.
// Fields stay unexported so the library adds no exported-field record; the
// node package keeps its own codexWriter shape and maps to this value.
type Writer struct {
	pid   int
	start string
}

// NewWriter constructs a writer identity.
func NewWriter(pid int, start string) Writer { return Writer{pid: pid, start: start} }

// PID is the writer process id.
func (w Writer) PID() int { return w.pid }

// Start is the captured process start mark ("" when the platform has none).
func (w Writer) Start() string { return w.start }
