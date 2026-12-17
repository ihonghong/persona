package kb

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	ProjectMemoryOutcome       = "outcome"
	ProjectMemoryDecision      = "decision"
	ProjectMemoryPitfall       = "pitfall"
	ProjectMemoryAgentReported = "agent_reported"
	// A lesson learned from an accepted task, and the tombstone of one the owner deleted (project_lessons.go).
	ProjectMemoryLesson        = "lesson"
	ProjectMemoryLessonRetired = "lesson_retired"
	// A generic tombstone for an outcome, decision or pitfall the owner or a bound direction lead retired
	// (#33599). It hides the record its supersedes_id names through the same generic supersedes filter.
	ProjectMemoryRetired = "memory_retired"
	// Verification of a lesson: learned when the supervisor accepted its task, or written by the owner.
	ProjectMemoryAccepted = "accepted"
	ProjectMemoryOwner    = "owner"
	// Origin tags whether a KB record or summary was authored by an automated agent or manually by a human.
	OriginAgent = "agent"
	OriginHuman = "human"
	// ProjectMemoryLeader marks a memory_retired tombstone written by a direction lead for its bound project.
	ProjectMemoryLeader = "leader"
)

// ErrMemoryRecordGone says the record a retire request names is absent from memory.jsonl.
var ErrMemoryRecordGone = errors.New("project memory record not found")

// ErrMemoryRetireLesson says the named record is a lesson, which has its own owner-only retirement route.
var ErrMemoryRetireLesson = errors.New("lessons are retired through the project lessons API, not memory retire")

// ProjectMemoryRecord is one worker outcome, decision or pitfall in a project's memory.jsonl. Turn is the transcript
// sequence that opens the turn and ItemIndex the outcome item's offset in it; together with the todo and agent they
// form the base ID. Decision and pitfall IDs add a kind and index. Optional fields keep M1 records readable: an empty
// Type is a legacy outcome, whose Decision and Reason describe one agent-reported decision. A lesson (#12295) keeps
// its text in Conclusion and adds Kind, how many accepted tasks taught it (Seen), when it was first and last taught,
// and the to-dos that taught it (Sources, the newest last).
type ProjectMemoryRecord struct {
	ID           string   `json:"id"`
	TodoID       string   `json:"todo_id"`
	Agent        string   `json:"agent"`
	Turn         int      `json:"turn"`
	ItemIndex    int      `json:"item_index"`
	Type         string   `json:"type,omitempty"`
	Conclusion   string   `json:"conclusion"`
	Links        []string `json:"links"`
	Question     string   `json:"question,omitempty"`
	Decision     string   `json:"decision"`
	Reason       string   `json:"reason"`
	Verification string   `json:"verification,omitempty"`
	Origin       string   `json:"origin,omitempty"`
	RecordedAt   string   `json:"recorded_at,omitempty"`
	SupersedesID string   `json:"supersedes_id,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	Seen         int      `json:"seen,omitempty"`
	FirstSeenAt  string   `json:"first_seen_at,omitempty"`
	LastSeenAt   string   `json:"last_seen_at,omitempty"`
	Sources      []string `json:"sources,omitempty"`
}

// ProjectMemoryDispatch is the bounded, newest-first project context for a dispatch. Decisions superseded by a newer
// record are omitted; distinct IDs are never merged, even when their questions or choices conflict.
type ProjectMemoryDispatch struct {
	Outcomes  []ProjectMemoryRecord
	Decisions []ProjectMemoryRecord
	Pitfalls  []ProjectMemoryRecord
}

// AppendProjectMemory appends record to a project's memory.jsonl unless its ID is already there. The disk file is the
// dedupe record, so replay after reopening the Engine is safe and a failed append claims nothing.
func (e *Engine) AppendProjectMemory(slug string, record ProjectMemoryRecord) error {
	return e.AppendProjectMemoryBatch(slug, []ProjectMemoryRecord{record})
}

// AppendProjectMemoryBatch appends one worker outcome batch under Store.mu. The last record is the base outcome and
// seals the batch: another completion route that sees it must not splice a different extraction into the same IDs.
// A retry with no base outcome fills only missing IDs. An unterminated torn tail is separated by a newline before the
// new records, so a malformed fragment can never consume a repaired record.
func (e *Engine) AppendProjectMemoryBatch(slug string, records []ProjectMemoryRecord) error {
	if len(records) == 0 {
		return nil
	}
	s := e.Store
	if s.readOnly {
		return ErrReadOnly
	}
	defer s.invalidatePrompt()
	raw := make([][]byte, len(records))
	ids := map[string]bool{}
	for i, record := range records {
		if record.ID == "" {
			return errors.New("project memory record has no id")
		}
		if ids[record.ID] {
			return errors.New("project memory batch has duplicate id " + record.ID)
		}
		ids[record.ID] = true
		encoded, err := json.Marshal(record)
		if err != nil {
			return err
		}
		raw[i] = encoded
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if err := s.checkProjectDetailWrite(slug, "project memory"); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.projectMemoryIDsLocked(slug)
	if err != nil {
		return err
	}
	if existing[records[len(records)-1].ID] {
		return nil
	}
	var payload bytes.Buffer
	for i, record := range records {
		if existing[record.ID] {
			continue
		}
		payload.Write(raw[i])
		payload.WriteByte('\n')
		existing[record.ID] = true
	}
	if payload.Len() == 0 {
		return nil
	}
	return appendProjectMemoryFile(s.path(KindProject, slug, "memory.jsonl"), payload.Bytes())
}

// projectMemoryIDsLocked reads every valid durable record ID. Callers hold s.mu.
func (s *Store) projectMemoryIDsLocked(slug string) (map[string]bool, error) {
	ids := map[string]bool{}
	f, err := os.Open(s.path(KindProject, slug, "memory.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return ids, nil
	}
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	scanErr := linesBack(f, info.Size(), logChunk, func(line []byte) bool {
		var record ProjectMemoryRecord
		if len(bytes.TrimSpace(line)) != 0 && json.Unmarshal(line, &record) == nil && record.ID != "" {
			ids[record.ID] = true
		}
		return true
	})
	closeErr := f.Close()
	if scanErr != nil {
		return nil, scanErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return ids, nil
}

func appendProjectMemoryFile(path string, payload []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && info.Size() > 0 {
		last := []byte{0}
		_, err = f.ReadAt(last, info.Size()-1)
		if err == nil && last[0] != '\n' {
			payload = append([]byte{'\n'}, payload...)
		}
	}
	if err == nil {
		_, err = f.Write(payload)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// ProjectMemoryHas reports whether a project's durable memory already holds id. An unreadable file counts as absent;
// the append that follows reports the error instead.
func (e *Engine) ProjectMemoryHas(slug, id string) bool {
	s := e.Store
	s.mu.Lock()
	defer s.mu.Unlock()
	has, err := s.projectMemoryHasLocked(slug, id)
	return err == nil && has
}

// projectMemoryHasLocked reads backwards until it finds id. Callers hold s.mu.
func (s *Store) projectMemoryHasLocked(slug, id string) (bool, error) {
	f, err := os.Open(s.path(KindProject, slug, "memory.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return false, err
	}
	found := false
	scanErr := linesBack(f, info.Size(), logChunk, func(line []byte) bool {
		var record ProjectMemoryRecord
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &record) != nil {
			return true
		}
		found = record.ID == id
		return !found
	})
	closeErr := f.Close()
	if scanErr != nil {
		return false, scanErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return found, nil
}

// ProjectMemory returns a project's latest memory records, newest first, reading only enough of the JSONL tail to
// satisfy limit. A missing or unreadable file has no records, like the project's other bounded text readers.
func (e *Engine) ProjectMemory(slug string, limit int) []ProjectMemoryRecord {
	if limit <= 0 {
		return nil
	}
	s := e.Store
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path(KindProject, slug, "memory.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	var out []ProjectMemoryRecord
	_ = linesBack(f, info.Size(), logChunk, func(line []byte) bool {
		var record ProjectMemoryRecord
		if len(bytes.TrimSpace(line)) != 0 && json.Unmarshal(line, &record) == nil {
			out = append(out, record)
		}
		return len(out) < limit
	})
	return out
}

// ProjectMemoryForDispatch reads backwards until each requested quota is filled or the file ends. ok is false when the
// file is missing, unreadable, empty, or has no usable records, allowing old projects to retain their legacy prompt.
func (e *Engine) ProjectMemoryForDispatch(slug string, outcomesMost, decisionsMost, pitfallsMost int) (out ProjectMemoryDispatch, ok bool) {
	s := e.Store
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path(KindProject, slug, "memory.jsonl"))
	if err != nil {
		return out, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return out, false
	}
	superseded := map[string]bool{}
	_ = linesBack(f, info.Size(), logChunk, func(line []byte) bool {
		var record ProjectMemoryRecord
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &record) != nil {
			return true
		}
		if record.SupersedesID != "" {
			superseded[record.SupersedesID] = true
		}
		switch record.Type {
		case "", ProjectMemoryOutcome:
			ok = true
			if len(out.Outcomes) < outcomesMost && !superseded[record.ID] {
				out.Outcomes = append(out.Outcomes, record)
			}
			// M1 stored one decision on its outcome row instead of a separate typed record.
			if record.Decision != "" && len(out.Decisions) < decisionsMost && !superseded[record.ID] {
				decision := record
				decision.ID = record.ID + ":legacy-decision"
				decision.Type = ProjectMemoryDecision
				decision.Conclusion = ""
				decision.Links = nil
				if !superseded[decision.ID] {
					out.Decisions = append(out.Decisions, decision)
				}
			}
		case ProjectMemoryDecision:
			ok = true
			if len(out.Decisions) < decisionsMost && !superseded[record.ID] {
				out.Decisions = append(out.Decisions, record)
			}
		case ProjectMemoryPitfall:
			ok = true
			if len(out.Pitfalls) < pitfallsMost && !superseded[record.ID] {
				out.Pitfalls = append(out.Pitfalls, record)
			}
		}
		return len(out.Outcomes) < outcomesMost || len(out.Decisions) < decisionsMost || len(out.Pitfalls) < pitfallsMost
	})
	return out, ok
}

// ProjectSummary streams summary.md without leading whitespace and returns at most limit runes, adding an ellipsis
// whenever unread content remains. It never turns a read error or an empty summary into fabricated project context.
func (s *Store) ProjectSummary(slug string, limit int) string {
	if limit <= 0 {
		return ""
	}
	f, err := os.Open(s.path(KindProject, slug, "summary.md"))
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var b strings.Builder
	started := false
	count := 0
	for {
		ch, _, err := r.ReadRune()
		if errors.Is(err, io.EOF) {
			return strings.TrimSpace(b.String())
		}
		if err != nil {
			return ""
		}
		if !started && unicode.IsSpace(ch) {
			continue
		}
		started = true
		b.WriteRune(ch)
		count++
		if count >= limit {
			break
		}
	}
	if _, _, err := r.ReadRune(); errors.Is(err, io.EOF) {
		return strings.TrimSpace(b.String())
	} else if err != nil {
		return ""
	}
	if limit == 1 {
		return "…"
	}
	text := []rune(b.String())
	return strings.TrimSpace(string(text[:limit-1])) + "…"
}

// AcceptedProjectMemoryDecision is one extracted decision recorded on supervisor acceptance.
// AcceptedProjectMemoryInput.AddDecision builds it.
type AcceptedProjectMemoryDecision struct {
	question string
	choice   string
	reason   string
}

// AcceptedProjectMemoryInput carries a supervisor-accepted task's outcome for append-only settlement into a project's
// memory.jsonl. NewAcceptedProjectMemoryInput builds it and AddDecision adds its decisions. The zero value settles
// nothing.
type AcceptedProjectMemoryInput struct {
	todoID     string
	agent      string
	doneAt     time.Time
	outcome    string
	links      []string
	decisions  []AcceptedProjectMemoryDecision
	pitfalls   []string
	recordedAt time.Time // when the settlement is recorded; zero is the time it is settled
}

// NewAcceptedProjectMemoryInput is the settlement of to-do todoID, accepted from agent's work that was done at doneAt,
// with its outcome, links and pitfalls and no decisions yet.
func NewAcceptedProjectMemoryInput(todoID, agent string, doneAt time.Time, outcome string, links, pitfalls []string) AcceptedProjectMemoryInput {
	return AcceptedProjectMemoryInput{todoID: todoID, agent: agent, doneAt: doneAt, outcome: outcome, links: links, pitfalls: pitfalls}
}

// AddDecision adds one decision the outcome reported: its question, the choice made and why.
func (in *AcceptedProjectMemoryInput) AddDecision(question, choice, reason string) {
	in.decisions = append(in.decisions, AcceptedProjectMemoryDecision{question: question, choice: choice, reason: reason})
}

// SettleAcceptedProjectMemory appends supervisor-accepted settlement records to a project's memory.jsonl, keyed
// idempotently by accepted:<todo_id>:<done_at>. Existing unsuperseded agent_reported outcome, decision, and pitfall
// records for the same todo are promoted via supersedes_id with verification="accepted"; when no worker records exist
// for a kind, the accepted outcome/decisions/pitfalls from in are written directly. Existing lines are never rewritten.
func (e *Engine) SettleAcceptedProjectMemory(slug string, in AcceptedProjectMemoryInput) error {
	if in.todoID == "" || in.doneAt.IsZero() {
		return nil
	}
	s := e.Store
	if s.readOnly {
		return ErrReadOnly
	}
	baseID := "accepted:" + in.todoID + ":" + in.doneAt.UTC().Format(time.RFC3339Nano)
	recorded := in.recordedAt
	if recorded.IsZero() {
		recorded = time.Now().UTC()
	}
	recordedAt := recorded.UTC().Format(time.RFC3339Nano)

	defer s.invalidatePrompt()
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if err := s.checkProjectDetailWrite(slug, "project memory"); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	all, existingIDs, err := s.projectMemoryRecordsLocked(slug)
	if err != nil {
		return err
	}
	if existingIDs[baseID] {
		return nil
	}
	superseded := map[string]bool{}
	for _, r := range all {
		if r.SupersedesID != "" {
			superseded[r.SupersedesID] = true
		}
	}
	isAgentReported := func(v string) bool {
		return v == "" || v == ProjectMemoryAgentReported
	}
	var promoteOutcomes, promoteDecisions, promotePitfalls []ProjectMemoryRecord
	var hasDecisionForTodo, hasPitfallForTodo bool
	for _, r := range all {
		if r.TodoID != in.todoID || superseded[r.ID] {
			continue
		}
		switch r.Type {
		case "", ProjectMemoryOutcome:
			if isAgentReported(r.Verification) {
				promoteOutcomes = append(promoteOutcomes, r)
			}
			// Legacy M1 outcome row with inline decision.
			if r.Decision != "" {
				legacyID := r.ID + ":legacy-decision"
				if !superseded[legacyID] {
					hasDecisionForTodo = true
					if isAgentReported(r.Verification) {
						d := r
						d.ID = legacyID
						d.Type = ProjectMemoryDecision
						d.Conclusion = ""
						d.Links = nil
						promoteDecisions = append(promoteDecisions, d)
					}
				}
			}
		case ProjectMemoryDecision:
			hasDecisionForTodo = true
			if isAgentReported(r.Verification) {
				promoteDecisions = append(promoteDecisions, r)
			}
		case ProjectMemoryPitfall:
			hasPitfallForTodo = true
			if isAgentReported(r.Verification) {
				promotePitfalls = append(promotePitfalls, r)
			}
		}
	}

	outcomeText := strings.TrimSpace(in.outcome)
	if len(promoteOutcomes) == 0 && len(promoteDecisions) == 0 && len(promotePitfalls) == 0 &&
		outcomeText == "" && len(in.decisions) == 0 && len(in.pitfalls) == 0 {
		return nil
	}

	var batch []ProjectMemoryRecord
	for i, orig := range promoteDecisions {
		batch = append(batch, ProjectMemoryRecord{
			ID:           fmt.Sprintf("%s/promote/decision/%d", baseID, i+1),
			TodoID:       in.todoID,
			Agent:        cmp.Or(orig.Agent, in.agent),
			Turn:         orig.Turn,
			ItemIndex:    orig.ItemIndex,
			Type:         ProjectMemoryDecision,
			Question:     orig.Question,
			Decision:     orig.Decision,
			Reason:       orig.Reason,
			Verification: ProjectMemoryAccepted,
			Origin:       cmp.Or(orig.Origin, OriginAgent),
			RecordedAt:   recordedAt,
			SupersedesID: orig.ID,
		})
	}
	if !hasDecisionForTodo {
		for i, d := range in.decisions {
			if strings.TrimSpace(d.question) == "" && strings.TrimSpace(d.choice) == "" {
				continue
			}
			batch = append(batch, ProjectMemoryRecord{
				ID:           fmt.Sprintf("%s/decision/%d", baseID, i+1),
				TodoID:       in.todoID,
				Agent:        in.agent,
				Type:         ProjectMemoryDecision,
				Question:     strings.TrimSpace(d.question),
				Decision:     strings.TrimSpace(d.choice),
				Reason:       strings.TrimSpace(d.reason),
				Verification: ProjectMemoryAccepted,
				Origin:       OriginAgent,
				RecordedAt:   recordedAt,
			})
		}
	}
	for i, orig := range promotePitfalls {
		batch = append(batch, ProjectMemoryRecord{
			ID:           fmt.Sprintf("%s/promote/pitfall/%d", baseID, i+1),
			TodoID:       in.todoID,
			Agent:        cmp.Or(orig.Agent, in.agent),
			Turn:         orig.Turn,
			ItemIndex:    orig.ItemIndex,
			Type:         ProjectMemoryPitfall,
			Conclusion:   orig.Conclusion,
			Verification: ProjectMemoryAccepted,
			Origin:       cmp.Or(orig.Origin, OriginAgent),
			RecordedAt:   recordedAt,
			SupersedesID: orig.ID,
		})
	}
	if !hasPitfallForTodo {
		for i, p := range in.pitfalls {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			batch = append(batch, ProjectMemoryRecord{
				ID:           fmt.Sprintf("%s/pitfall/%d", baseID, i+1),
				TodoID:       in.todoID,
				Agent:        in.agent,
				Type:         ProjectMemoryPitfall,
				Conclusion:   p,
				Verification: ProjectMemoryAccepted,
				Origin:       OriginAgent,
				RecordedAt:   recordedAt,
			})
		}
	}

	// Seal the batch with baseID as the final outcome record so retries and restarts are idempotent.
	seal := ProjectMemoryRecord{
		ID:           baseID,
		TodoID:       in.todoID,
		Agent:        in.agent,
		Type:         ProjectMemoryOutcome,
		Conclusion:   outcomeText,
		Links:        mergeUniqueMemoryLinks(in.links, nil),
		Verification: ProjectMemoryAccepted,
		Origin:       OriginAgent,
		RecordedAt:   recordedAt,
	}
	if n := len(promoteOutcomes); n > 0 {
		for i := 0; i < n-1; i++ {
			orig := promoteOutcomes[i]
			batch = append(batch, ProjectMemoryRecord{
				ID:           fmt.Sprintf("%s/promote/outcome/%d", baseID, i+1),
				TodoID:       in.todoID,
				Agent:        cmp.Or(orig.Agent, in.agent),
				Turn:         orig.Turn,
				ItemIndex:    orig.ItemIndex,
				Type:         ProjectMemoryOutcome,
				Conclusion:   orig.Conclusion,
				Links:        slices.Clone(orig.Links),
				Verification: ProjectMemoryAccepted,
				Origin:       cmp.Or(orig.Origin, OriginAgent),
				RecordedAt:   recordedAt,
				SupersedesID: orig.ID,
			})
		}
		last := promoteOutcomes[n-1]
		seal.Agent = cmp.Or(in.agent, last.Agent)
		seal.Turn = last.Turn
		seal.ItemIndex = last.ItemIndex
		seal.Conclusion = cmp.Or(outcomeText, last.Conclusion)
		seal.Links = mergeUniqueMemoryLinks(in.links, last.Links)
		seal.Origin = cmp.Or(last.Origin, OriginAgent)
		seal.SupersedesID = last.ID
	}
	batch = append(batch, seal)

	var payload bytes.Buffer
	for _, r := range batch {
		if existingIDs[r.ID] {
			continue
		}
		encoded, err := json.Marshal(r)
		if err != nil {
			return err
		}
		payload.Write(encoded)
		payload.WriteByte('\n')
		existingIDs[r.ID] = true
	}
	if payload.Len() == 0 {
		return nil
	}
	return appendProjectMemoryFile(s.path(KindProject, slug, "memory.jsonl"), payload.Bytes())
}

// RetireProjectMemory appends a memory_retired tombstone for one effective outcome, decision or pitfall of slug. The
// tombstone names the target through SupersedesID, so every read that already honors supersedes_id stops showing it
// without a read-path change. Retiring the M1 inline decision uses its synthesized "<outcome id>:legacy-decision" id.
//
// A second retire of the same id returns the existing tombstone without writing another line (idempotent). A missing
// id fails with ErrMemoryRecordGone and writes nothing; a lesson id fails with ErrMemoryRetireLesson because lessons
// have their own owner-only route. by is ProjectMemoryOwner or ProjectMemoryLeader and is stored as Verification.
func (e *Engine) RetireProjectMemory(slug, id, reason, by string, now time.Time) (ProjectMemoryRecord, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ProjectMemoryRecord{}, fmt.Errorf("%w: empty id", ErrMemoryRecordGone)
	}
	if by != ProjectMemoryLeader {
		by = ProjectMemoryOwner
	}
	s := e.Store
	if s.readOnly {
		return ProjectMemoryRecord{}, ErrReadOnly
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if err := s.checkProjectDetailWrite(slug, "project memory"); err != nil {
		return ProjectMemoryRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, _, err := s.projectMemoryRecordsLocked(slug)
	if err != nil {
		return ProjectMemoryRecord{}, err
	}
	for _, r := range all { // idempotent: the first tombstone for the id wins
		if r.Type == ProjectMemoryRetired && r.SupersedesID == id {
			return r, nil
		}
	}
	target, snapshot, err := findMemoryRetireTarget(all, id)
	if err != nil {
		return ProjectMemoryRecord{}, err
	}
	if target.Type == ProjectMemoryLesson || target.Type == ProjectMemoryLessonRetired {
		return ProjectMemoryRecord{}, ErrMemoryRetireLesson
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var idBytes [4]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return ProjectMemoryRecord{}, err
	}
	tomb := ProjectMemoryRecord{
		ID:           "memory-retired-" + hex.EncodeToString(idBytes[:]),
		Type:         ProjectMemoryRetired,
		SupersedesID: id,
		Conclusion:   snapshot,
		Reason:       strings.TrimSpace(reason),
		Verification: by,
		RecordedAt:   now.UTC().Format(time.RFC3339Nano),
	}
	encoded, err := json.Marshal(tomb)
	if err != nil {
		return ProjectMemoryRecord{}, err
	}
	if err := appendProjectMemoryFile(s.path(KindProject, slug, "memory.jsonl"), append(encoded, '\n')); err != nil {
		return ProjectMemoryRecord{}, err
	}
	return tomb, nil
}

// legacyDecisionIDSuffix marks the synthesized id of an M1 outcome row's inline decision.
const legacyDecisionIDSuffix = ":legacy-decision"

// findMemoryRetireTarget resolves a retire id against the durable records. Direct record ids match first; the
// synthesized "<outcome id>:legacy-decision" id resolves to its M1 outcome row. It returns the record to snapshot and
// the text to keep in the tombstone.
func findMemoryRetireTarget(all []ProjectMemoryRecord, id string) (ProjectMemoryRecord, string, error) {
	for _, r := range all {
		if r.ID == id {
			return r, projectMemorySnapshotText(r), nil
		}
	}
	if base, ok := strings.CutSuffix(id, legacyDecisionIDSuffix); ok && base != "" {
		for _, r := range all {
			if r.ID == base && strings.TrimSpace(r.Decision) != "" {
				return r, projectMemoryDecisionText(r), nil
			}
		}
	}
	return ProjectMemoryRecord{}, "", fmt.Errorf("%w: %s", ErrMemoryRecordGone, id)
}

// projectMemorySnapshotText is the one-line original text a tombstone keeps for audit and the retire receipt.
func projectMemorySnapshotText(r ProjectMemoryRecord) string {
	if r.Type == ProjectMemoryDecision {
		return projectMemoryDecisionText(r)
	}
	if text := collapseMemoryLine(r.Conclusion); text != "" {
		return text
	}
	return projectMemoryDecisionText(r)
}

// projectMemoryDecisionText renders a decision record (or an M1 outcome's inline decision) as question -> choice
// with its reason, matching the leader snapshot's decision line body.
func projectMemoryDecisionText(r ProjectMemoryRecord) string {
	q, c, reason := collapseMemoryLine(r.Question), collapseMemoryLine(r.Decision), collapseMemoryLine(r.Reason)
	body := c
	switch {
	case q != "" && c != "":
		body = q + " -> " + c
	case q != "":
		body = q
	}
	if reason != "" {
		body += " (reason: " + reason + ")"
	}
	return body
}

// projectMemoryEntry is one effective, retirable memory line for kb_get section=memory: an outcome, decision or
// pitfall with the exact id the model passes back to retire_memory. A legacy inline decision keeps its synthesized
// ":legacy-decision" id.
type projectMemoryEntry struct {
	ID         string
	Kind       string
	Text       string
	RecordedAt string
}

// ProjectMemoryEffective reads memory.jsonl and returns the outcome/decision/pitfall records that currently reach
// dispatches and snapshots: records no supersedes link hides, newest first. Tombstones and lessons are excluded;
// M1 inline decisions are exposed with their synthesized id beside their outcome row.
func (e *Engine) ProjectMemoryEffective(slug string) []projectMemoryEntry {
	s := e.Store
	s.mu.Lock()
	defer s.mu.Unlock()
	all, _, err := s.projectMemoryRecordsLocked(slug)
	if err != nil {
		return nil
	}
	superseded := map[string]bool{}
	for _, r := range all {
		if r.SupersedesID != "" {
			superseded[r.SupersedesID] = true
		}
	}
	var out []projectMemoryEntry
	for i := len(all) - 1; i >= 0; i-- {
		r := all[i]
		switch r.Type {
		case "", ProjectMemoryOutcome:
			if superseded[r.ID] {
				continue
			}
			if text := collapseMemoryLine(r.Conclusion); text != "" {
				out = append(out, projectMemoryEntry{ID: r.ID, Kind: ProjectMemoryOutcome, Text: text, RecordedAt: r.RecordedAt})
			}
			if r.Decision != "" {
				legacyID := r.ID + legacyDecisionIDSuffix
				if !superseded[legacyID] {
					out = append(out, projectMemoryEntry{ID: legacyID, Kind: ProjectMemoryDecision,
						Text: projectMemoryDecisionText(r), RecordedAt: r.RecordedAt})
				}
			}
		case ProjectMemoryDecision:
			if superseded[r.ID] {
				continue
			}
			if text := projectMemoryDecisionText(r); text != "" {
				out = append(out, projectMemoryEntry{ID: r.ID, Kind: ProjectMemoryDecision, Text: text, RecordedAt: r.RecordedAt})
			}
		case ProjectMemoryPitfall:
			if superseded[r.ID] {
				continue
			}
			if text := collapseMemoryLine(r.Conclusion); text != "" {
				out = append(out, projectMemoryEntry{ID: r.ID, Kind: ProjectMemoryPitfall, Text: text, RecordedAt: r.RecordedAt})
			}
		}
	}
	return out
}

// projectMemoryRecordsLocked reads every valid JSONL record in chronological order along with the set of IDs.
// Callers hold s.mu.
func (s *Store) projectMemoryRecordsLocked(slug string) ([]ProjectMemoryRecord, map[string]bool, error) {
	ids := map[string]bool{}
	f, err := os.Open(s.path(KindProject, slug, "memory.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ids, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var out []ProjectMemoryRecord
	r := bufio.NewReader(f)
	for {
		line, readErr := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var rec ProjectMemoryRecord
			if json.Unmarshal(line, &rec) == nil && rec.ID != "" {
				out = append(out, rec)
				ids[rec.ID] = true
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, nil, readErr
		}
	}
	return out, ids, nil
}

func mergeUniqueMemoryLinks(primary, fallback []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range [][]string{primary, fallback} {
		for _, link := range list {
			link = strings.TrimSpace(link)
			if link != "" && !seen[link] {
				seen[link] = true
				out = append(out, link)
			}
		}
	}
	return out
}

// LeaderKBMemoryEntry is one deterministic, single-line memory.jsonl decision, pitfall, or lesson entry formatted for
// a direction leader's snapshot and compaction recovery. FormatLeaderKBMemory makes it.
type LeaderKBMemoryEntry struct {
	source string
	text   string
}

// Source is where the entry comes from: project/<slug>/memory.jsonl#<record id>.
func (e LeaderKBMemoryEntry) Source() string { return e.source }

// Text is the entry's single line.
func (e LeaderKBMemoryEntry) Text() string { return e.text }

// FormatLeaderKBMemory formats a project's bounded memory.jsonl effective decisions, pitfalls, and optional fresh
// lessons into deterministic single-line entries capped at maxBytes UTF-8 bytes. Output never embeds wall-clock time so
// unchanged project memory produces byte-identical leader snapshot sections.
func FormatLeaderKBMemory(slug string, mem ProjectMemoryDispatch, lessons []ProjectMemoryRecord, maxBytes int) []LeaderKBMemoryEntry {
	if maxBytes <= 0 {
		return nil
	}
	left := maxBytes
	seen := map[string]bool{}
	var out []LeaderKBMemoryEntry
	add := func(id, raw string) bool {
		line := collapseMemoryLine(raw)
		if line == "" || left <= 0 {
			return false
		}
		norm := strings.ToLower(line)
		if seen[norm] {
			return false
		}
		if len(line) > left {
			if left < 32 {
				return false
			}
			line = clipUTF8MemoryBytes(line, left)
			if line == "" {
				return false
			}
		}
		seen[norm] = true
		left -= len(line)
		out = append(out, LeaderKBMemoryEntry{
			source: "project/" + slug + "/memory.jsonl#" + id,
			text:   line,
		})
		return true
	}
	verOf := func(v string) string {
		if v == "" {
			return ProjectMemoryAgentReported
		}
		return v
	}
	for _, d := range mem.Decisions {
		q, c, reason := collapseMemoryLine(d.Question), collapseMemoryLine(d.Decision), collapseMemoryLine(d.Reason)
		if q == "" && c == "" {
			continue
		}
		body := c
		if q != "" && c != "" {
			body = q + " -> " + c
		} else if q != "" {
			body = q
		}
		if reason != "" {
			body += " (reason: " + reason + ")"
		}
		if !add(d.ID, fmt.Sprintf("[decision|%s] %s", verOf(d.Verification), body)) && left < 32 {
			return out
		}
	}
	for _, p := range mem.Pitfalls {
		text := collapseMemoryLine(p.Conclusion)
		if text == "" {
			continue
		}
		if !add(p.ID, fmt.Sprintf("[pitfall|%s] %s", verOf(p.Verification), text)) && left < 32 {
			return out
		}
	}
	for _, l := range lessons {
		text := collapseMemoryLine(l.Conclusion)
		if text == "" {
			continue
		}
		tag := "lesson"
		if l.Kind != "" {
			tag += ":" + l.Kind
		}
		line := fmt.Sprintf("[%s] %s", tag, text)
		if l.Seen > 1 {
			line += fmt.Sprintf(" (seen %dx)", l.Seen)
		}
		if !add(l.ID, line) && left < 32 {
			return out
		}
	}
	return out
}

func collapseMemoryLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipUTF8MemoryBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		return ""
	}
	limit := maxBytes - len(ellipsis)
	cut := 0
	for i, r := range s {
		w := utf8.RuneLen(r)
		if i+w > limit {
			break
		}
		cut = i + w
	}
	if cut == 0 {
		return ""
	}
	return strings.TrimRightFunc(s[:cut], unicode.IsSpace) + ellipsis
}
