package light

// Exported aliases keep the adapter records reachable from the node delegation shims while the
// struct definitions stay unexported: a new application package starts at zero exported-field records.
type DiskSession = diskSession
type DiskStore = diskStore
type FullIndex = fullIndex
type TranscriptCache = transcriptCache
type Entry = entry
type Message = message
type Block = block
type ResumeSend = resumeSend
type ResumeParams = resumeParams
type Model = modelRecord
type Provider = providerRecord
type Skipped = skippedRecord
type Default = defaultChoice
type ProvidersAnswer = providersAnswer
