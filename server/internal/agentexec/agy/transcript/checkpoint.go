package transcript

// Checkpoint is a folded compact checkpoint identity and the input that preceded it.
type AgyCheckpoint struct {
	key        string
	afterInput string
	explicit   bool
}
