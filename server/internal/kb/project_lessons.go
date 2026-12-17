package kb

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Lessons learned from accepted tasks (#12295; docs/assistant/todos.md "Lessons from accepted tasks"). They are typed
// records in the project's memory.jsonl, beside the worker outcomes, decisions and pitfalls (M1), and are never changed
// in place. A lesson taught again, or corrected by the owner, is appended as a record that supersedes it. A deleted
// lesson gets a lesson_retired tombstone that keeps its kind and text. Readers keep the newest record of each chain
// and track the IDs and readable text of deleted versions, so the learner can reject them. A manager from before
// lessons skips these types (ProjectMemoryForDispatch reads only the types it knows).

// The lesson kinds.
const (
	LessonRepeatedMistake = "repeated_mistake" // a mistake the work made and had to redo
	LessonMissingContext  = "missing_context"  // background the owner or the supervisor had to add
	LessonWastedStep      = "wasted_step"      // a step that cost time and did not help
	LessonImprovement     = "improvement"      // a better way to run this kind of work
)

// LessonKinds are the kinds in the order the apps list them.
var LessonKinds = []string{LessonRepeatedMistake, LessonMissingContext, LessonWastedStep, LessonImprovement}

// ValidLessonKind says whether kind is one of LessonKinds.
func ValidLessonKind(kind string) bool {
	for _, k := range LessonKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// projectLessonsScanMost bounds how much of memory.jsonl's tail a lessons read goes through, in bytes. Lessons are a few
// lines per accepted task, and a lesson that was taught again or edited has a newer record anyway. A variable so a test
// can make it small.
var projectLessonsScanMost int64 = 8 << 20

// ErrLessonChanged: the lesson a write supersedes is not its newest version any more. It was taught again, edited or
// deleted after it was read.
var ErrLessonChanged = errors.New("the lesson changed since it was read")

// ProjectLessons is a project's lessons as memory.jsonl has them now.
type ProjectLessons struct {
	// Live is the newest version of every lesson not deleted, newest first.
	Live []ProjectMemoryRecord
	// Retired are the tombstones of deleted lessons, each with the deleted lesson's kind and text, newest first.
	Retired []ProjectMemoryRecord
	// RetiredTextByID holds tombstones and their earlier versions. It includes the last linked ID even when
	// its record could not be read, with an empty string in place of the missing text.
	RetiredTextByID map[string]string
	// IDs are every lesson record and tombstone read, older versions included.
	IDs map[string]bool
}

// Find is the live lesson with this ID (only a newest version is live).
func (l ProjectLessons) Find(id string) (ProjectMemoryRecord, bool) {
	for _, r := range l.Live {
		if r.ID == id {
			return r, true
		}
	}
	return ProjectMemoryRecord{}, false
}

// LessonKey is a lesson's text reduced for comparing two lessons: its letters and digits in lower case, so spacing,
// punctuation and case never make two copies of one lesson.
func LessonKey(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ProjectLessons reads a project's lessons. A missing or unreadable file has none.
func (e *Engine) ProjectLessons(slug string) ProjectLessons {
	s := e.Store
	s.mu.Lock()
	defer s.mu.Unlock()
	l, _ := s.projectLessonsLocked(slug)
	return l
}

// projectLessonsLocked reads the lesson records of memory.jsonl's tail, newest first. A record seen later in the read
// (older) that a newer one supersedes or retires is an earlier version and not live. Callers hold s.mu.
func (s *Store) projectLessonsLocked(slug string) (ProjectLessons, error) {
	out := ProjectLessons{IDs: map[string]bool{}}
	f, err := os.Open(s.path(KindProject, slug, "memory.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return out, err
	}
	size, start := info.Size(), int64(0)
	var partialFirstLine bool
	if size > projectLessonsScanMost {
		start = size - projectLessonsScanMost
		var preceding [1]byte
		if _, err := f.ReadAt(preceding[:], start-1); err != nil {
			return out, err
		}
		partialFirstLine = preceding[0] != '\n'
	}
	remaining := size - start
	superseded := map[string]bool{}
	err = linesBack(io.NewSectionReader(f, start, remaining), remaining, logChunk, func(line []byte) bool {
		if partialFirstLine && remaining == int64(len(line)) {
			return false // this is only the end of the oldest line in range
		}
		remaining -= int64(len(line)) + 1
		var r ProjectMemoryRecord
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &r) != nil || r.ID == "" {
			return true
		}
		if r.Type != ProjectMemoryLesson && r.Type != ProjectMemoryLessonRetired {
			return true
		}
		out.IDs[r.ID] = true
		if r.SupersedesID != "" {
			superseded[r.SupersedesID] = true
		}
		switch {
		case r.Type == ProjectMemoryLessonRetired:
			out.Retired = append(out.Retired, r)
		case !superseded[r.ID] && strings.TrimSpace(r.Conclusion) != "":
			out.Live = append(out.Live, r)
		}
		// Newer records were read first, so a tombstone or its descendant has already marked this version.
		if _, retired := out.RetiredTextByID[r.ID]; retired || r.Type == ProjectMemoryLessonRetired {
			if out.RetiredTextByID == nil {
				out.RetiredTextByID = map[string]string{}
			}
			out.RetiredTextByID[r.ID] = r.Conclusion
			if _, known := out.RetiredTextByID[r.SupersedesID]; r.SupersedesID != "" && !known {
				out.RetiredTextByID[r.SupersedesID] = ""
			}
		}
		return true
	})
	return out, err
}

// UpdateProjectLessons appends what plan decides from the project's lessons as they are now, under the store's lock,
// so a lesson taught again, the owner's edit and a deletion can never supersede the same version twice. Every record
// is a lesson or a tombstone with an ID no lesson record has. One that supersedes names the newest version of a live
// lesson (else ErrLessonChanged), and a tombstone always names the lesson it retires. Nothing is written when plan
// returns no records or an error. Answers the records appended.
func (e *Engine) UpdateProjectLessons(slug string, plan func(ProjectLessons) ([]ProjectMemoryRecord, error)) ([]ProjectMemoryRecord, error) {
	s := e.Store
	if s.readOnly {
		return nil, ErrReadOnly
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if err := s.checkProjectDetailWrite(slug, "project lessons"); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.projectLessonsLocked(slug)
	if err != nil {
		return nil, err
	}
	records, err := plan(cur)
	if err != nil || len(records) == 0 {
		return nil, err
	}
	live := make(map[string]bool, len(cur.Live))
	for _, r := range cur.Live {
		live[r.ID] = true
	}
	taken := make(map[string]bool, len(cur.IDs)+len(records))
	for id := range cur.IDs {
		taken[id] = true
	}
	var payload bytes.Buffer
	for _, r := range records {
		switch {
		case r.ID == "" || taken[r.ID]:
			return nil, fmt.Errorf("lesson record id %q is empty or taken", r.ID)
		case r.Type != ProjectMemoryLesson && r.Type != ProjectMemoryLessonRetired:
			return nil, fmt.Errorf("lesson record %q has type %q", r.ID, r.Type)
		case r.Type == ProjectMemoryLessonRetired && r.SupersedesID == "":
			return nil, fmt.Errorf("lesson tombstone %q names no lesson", r.ID)
		case r.Type == ProjectMemoryLesson && strings.TrimSpace(r.Conclusion) == "":
			return nil, fmt.Errorf("lesson %q has no text", r.ID)
		}
		if r.SupersedesID != "" {
			if !live[r.SupersedesID] {
				return nil, ErrLessonChanged
			}
			delete(live, r.SupersedesID) // one successor per version
		}
		taken[r.ID] = true
		if r.Type == ProjectMemoryLesson {
			live[r.ID] = true
		}
		encoded, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		payload.Write(encoded)
		payload.WriteByte('\n')
	}
	if err := appendProjectMemoryFile(s.path(KindProject, slug, "memory.jsonl"), payload.Bytes()); err != nil {
		return nil, err
	}
	return records, nil
}

// Lesson selection bounds shared by worker dispatch and direction leader snapshots.
const (
	LessonFresh         = 90 * 24 * time.Hour // a lesson not taught again for this long is no longer handed out
	LessonsShownMost    = 5                   // lessons a new Agent or leader gets
	LessonsShownPerKind = 2
	LessonsShownRunes   = 1200
	LessonSourcesMost   = 5 // to-dos a lesson keeps as the ones that taught it
)

// FoundLesson is one tidied lesson returned by the retrospective model. NewFoundLesson builds it; it is comparable.
type FoundLesson struct {
	kind   string
	text   string
	sameAs string
}

// NewFoundLesson is a lesson of kind saying text; sameAs is the ID of the known lesson the model says it repeats, or "".
func NewFoundLesson(kind, text, sameAs string) FoundLesson {
	return FoundLesson{kind: kind, text: text, sameAs: sameAs}
}

// Text is what the lesson says.
func (l FoundLesson) Text() string { return l.text }

// LessonKeyForCompletion deterministically keys one completion of a to-do among lesson IDs.
func LessonKeyForCompletion(todoID string, doneAt time.Time) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(todoID + "@" + doneAt.UTC().Format(time.RFC3339Nano)))
	return fmt.Sprintf("lesson-%016x", h.Sum64())
}

// LessonsLearned reports whether l already contains any record written for completion key.
func LessonsLearned(l ProjectLessons, key string) bool {
	for id := range l.IDs {
		if strings.HasPrefix(id, key+"-") {
			return true
		}
	}
	return false
}

// PlanLessons computes the append-only lesson records for one completion (key, todoID) against cur: merging
// repeats by SameAs or normalized text while honoring deletions and preserving owner-edited text.
func PlanLessons(cur ProjectLessons, todoID, key string, now time.Time, found []FoundLesson) []ProjectMemoryRecord {
	if LessonsLearned(cur, key) {
		return nil
	}
	retiredKeys := map[string]bool{}
	for _, text := range cur.RetiredTextByID {
		if k := LessonKey(text); k != "" {
			retiredKeys[k] = true
		}
	}
	live := slices.Clone(cur.Live)
	byKey := map[string]int{}
	for i := len(live) - 1; i >= 0; i-- {
		byKey[LessonKey(live[i].Conclusion)] = i
	}
	at := now.UTC().Format(time.RFC3339Nano)
	var out []ProjectMemoryRecord
	for i, l := range found {
		k := LessonKey(l.text)
		if _, retired := cur.RetiredTextByID[l.sameAs]; retired || retiredKeys[k] {
			continue
		}
		target := -1
		if l.sameAs != "" {
			target = slices.IndexFunc(live, func(r ProjectMemoryRecord) bool { return r.ID == l.sameAs })
		}
		if j, ok := byKey[k]; target < 0 && ok {
			target = j
		}
		id := fmt.Sprintf("%s-%d", key, i+1)
		if target >= 0 {
			old := live[target]
			if slices.Contains(old.Sources, todoID) {
				continue
			}
			r := old
			r.ID, r.SupersedesID, r.TodoID, r.RecordedAt, r.LastSeenAt = id, old.ID, todoID, at, at
			if old.Origin == OriginHuman || old.Verification == ProjectMemoryOwner {
				r.Origin = OriginHuman
			} else {
				r.Origin = OriginAgent
			}
			r.Seen = max(old.Seen, 1) + 1
			r.FirstSeenAt = cmp.Or(old.FirstSeenAt, old.RecordedAt, at)
			r.Sources = append(slices.Clone(old.Sources), todoID)
			if len(r.Sources) > LessonSourcesMost {
				r.Sources = r.Sources[len(r.Sources)-LessonSourcesMost:]
			}
			live[target] = r
			out = append(out, r)
			continue
		}
		r := ProjectMemoryRecord{ID: id, Type: ProjectMemoryLesson, Kind: l.kind, Conclusion: l.text, TodoID: todoID,
			Verification: ProjectMemoryAccepted, Origin: OriginAgent, RecordedAt: at, Seen: 1, FirstSeenAt: at, LastSeenAt: at, Sources: []string{todoID}}
		byKey[k] = len(live)
		live = append(live, r)
		out = append(out, r)
	}
	return out
}

// LessonLastSeen reports when a lesson record was last taught or corrected.
func LessonLastSeen(r ProjectMemoryRecord) (time.Time, bool) {
	for _, v := range []string{r.LastSeenAt, r.RecordedAt} {
		if at, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// LessonStale reports whether r has not been taught again within LessonFresh (or lacks a valid timestamp).
func LessonStale(r ProjectMemoryRecord, now time.Time) bool {
	at, ok := LessonLastSeen(r)
	return !ok || now.Sub(at) > LessonFresh
}

// LessonsInOrder orders lessons by repetition count descending, then most recently taught.
func LessonsInOrder(list []ProjectMemoryRecord) []ProjectMemoryRecord {
	list = slices.Clone(list)
	sort.SliceStable(list, func(i, j int) bool {
		if a, b := max(list[i].Seen, 1), max(list[j].Seen, 1); a != b {
			return a > b
		}
		a, _ := LessonLastSeen(list[i])
		b, _ := LessonLastSeen(list[j])
		return a.After(b)
	})
	return list
}

// LessonsToShow selects bounded fresh live lessons in LessonsInOrder, at most LessonsShownPerKind per kind,
// LessonsShownMost total, and LessonsShownRunes of text.
func LessonsToShow(live []ProjectMemoryRecord, now time.Time) []ProjectMemoryRecord {
	var out []ProjectMemoryRecord
	perKind := map[string]int{}
	runes := 0
	for _, r := range LessonsInOrder(live) {
		n := len([]rune(r.Conclusion))
		if LessonStale(r, now) || perKind[r.Kind] >= LessonsShownPerKind || runes+n > LessonsShownRunes {
			continue
		}
		perKind[r.Kind]++
		runes += n
		out = append(out, r)
		if len(out) == LessonsShownMost {
			break
		}
	}
	return out
}
