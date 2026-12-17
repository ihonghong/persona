package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The pushed web read first asks for this cheap validator (#13804). It hashes the write revision, stable view classes
// and list settings and labels. Formatting every row, its brief, lineage and runs just to answer 304 was the costly
// part of #9590's full-list ETag. The old GET /todos response is unchanged.
//
// A full read emits a token for its projection inputs when its write revision and stable classes still agree.
// A concurrent change can cost a later full read. The per-process instance prevents a restarted manager from
// reusing a token.
type todoRevisionBook struct {
	writes     atomic.Uint64
	categories atomic.Uint64
	seed       sync.Once
	once       sync.Once
	instance   string
}

func (b *todoRevisionBook) changed() {
	// Process-local; a millisecond seed keeps a persisted card mark comparable after restart and exact in JavaScript.
	b.seed.Do(func() { b.writes.Store(uint64(time.Now().UnixMilli())) })
	b.writes.Add(1)
}

type todoListRevision struct {
	rows, categories uint64
}

func (b *todoRevisionBook) listRevision() todoListRevision {
	return todoListRevision{rows: b.writes.Load(), categories: b.categories.Load()}
}

func (b *todoRevisionBook) id() string {
	b.once.Do(func() { b.instance = randomHex(16) })
	return b.instance
}

// todoRevisionChanged invalidates a list and schedules its refresh, including changes outside the to-do rows.
func (s *Service) todoRevisionChanged() {
	s.trevision.changed()
	s.todoListResponses.sessions.Invalidate("")
	s.todosPushSoon()
}

func (s *Service) todoCategoriesChanged() {
	s.trevision.categories.Add(1)
	s.todosPushSoon()
}

// todoRevisionPrefs are the effective settings that affect the list projection.
type todoRevisionPrefs struct {
	V2                      bool // retained in the settings fingerprint
	FoldChildren            bool
	PendingReview           int
	CanWait                 int
	Timezone                string
	AutoSeen                string
	QuietHours              string
	DigestMinutes           int
	RestartResume           bool
	PrioritizeOwnerRequests bool
}

func todoRevisionPrefsOf(v Settings) todoRevisionPrefs {
	return todoRevisionPrefs{
		V2: true, FoldChildren: v.todosV2FoldChildrenOn(),
		PendingReview: v.todosV2PendingReviewSLAHours(), CanWait: v.todosV2CanWaitSLAHours(),
		Timezone: v.Timezone, AutoSeen: v.todosV2AutoSeenMode(), QuietHours: v.todosV2QuietHours(),
		DigestMinutes: v.todosV2DigestWindowMinutes(), RestartResume: v.restartAutoResumeOn(),
		PrioritizeOwnerRequests: prioritizeOwnerRequestsOf(v),
	}
}

func todoReadMetadataOf(v Settings) assistantwire.TodoReadMetadata {
	raw, _ := json.Marshal(todoRevisionPrefsOf(v))
	sum := sha256.Sum256(raw)
	return assistantwire.TodoReadMetadata{
		SettingsRevision: hex.EncodeToString(sum[:16]),
		TodoContract: &assistantwire.TodoReadCapabilities{
			Version: 1, CanonicalStates: true, ProjectGroups: true, PrimaryWait: true, PendingDecisions: true, WriteCounts: true,
		},
	}
}

func (s *Service) todoCountRevision(writes uint64, cfg Settings, counts assistantwire.TodoBoardCounts) string {
	return todolist.CountRevision(s.trevision.id(), writes, todoReadMetadataOf(cfg).SettingsRevision, counts)
}

// todoBoardCountsAt projects the complete board at now and returns its canonical totals, the same counts the
// GET /todos board stamps into count_revision. Write receipts fingerprint these full-board totals so a base
// revision names the snapshot the bounded write delta is applied to; the delta itself stays window-scoped.
func (s *Service) todoBoardCountsAt(ctx context.Context, now time.Time, cfg Settings) (assistantwire.TodoBoardCounts, error) {
	rows, err := s.collectTodoRows(ctx, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return assistantwire.TodoBoardCounts{}, err
	}
	p := s.projectTodoRows(ctx, rows, now, nil, cfg, false)
	if p.err != nil {
		return assistantwire.TodoBoardCounts{}, p.err
	}
	applyTodoProjection(rows, p)
	board := buildTodoBoardProjectionWithOptions(rows, nil, cfg.todosV2FoldChildrenOn(), p.counts())
	return board.Counts, nil
}

// todoRevisionView is the comparable part of a row's view, with its id, in a JSON-encodable form.
type todoRevisionView struct {
	ID       string                        `json:"id"`
	Phase    assistantwire.TodoPhase       `json:"phase"`
	Section  assistantwire.TodoListSection `json:"section"`
	Reason   assistantwire.TodoReason      `json:"reason"`
	Asks     string                        `json:"asks,omitempty"`
	Inactive int64                         `json:"inactive,omitempty"`
	CanWait  bool                          `json:"can_wait,omitempty"`
	Seen     bool                          `json:"seen,omitempty"`
	Steps    assistantwire.TodoStepCount   `json:"steps"`
}

func todoRevisionViewOf(id string, c todoClass) todoRevisionView {
	return todoRevisionView{ID: id, Phase: c.phase, Section: c.section, Reason: c.reason, Asks: c.asks,
		Inactive: c.inactive, CanWait: c.canWait, Seen: c.seen, Steps: c.steps}
}

func (s *Service) todoRevisionFor(revision todoListRevision, views []todoRevisionView, known bool, prefs todoRevisionPrefs, labels map[string]string) string {
	slices.SortFunc(views, func(a, b todoRevisionView) int { return strings.Compare(a.ID, b.ID) })
	// JSON sorts map keys, so the fingerprint is stable across reads of the same direction labels.
	raw, _ := json.Marshal(struct {
		Instance   string             `json:"instance"`
		Writes     uint64             `json:"writes"`
		Categories uint64             `json:"categories,omitempty"`
		Known      bool               `json:"known"`
		Views      []todoRevisionView `json:"views"`
		Prefs      todoRevisionPrefs  `json:"prefs"`
		Labels     map[string]string  `json:"labels"`
	}{Instance: s.trevision.id(), Writes: revision.rows, Categories: revision.categories, Known: known, Views: views, Prefs: prefs, Labels: labels})
	sum := sha256.Sum256(raw)
	return `W/"tr1-` + hex.EncodeToString(sum[:16]) + `"`
}

func (s *Service) todoRevisionViews() ([]todoRevisionView, bool) {
	b := &s.tview
	b.mu.Lock()
	defer b.mu.Unlock()
	views := make([]todoRevisionView, 0, len(b.listed))
	for id, class := range b.listed {
		views = append(views, todoRevisionViewOf(id, class.view))
	}
	return views, b.listed != nil
}

// todoRevisionCurrent reads stable classes and the small set of settings and labels that can change a list
// independently of its rows. It never loads, formats or projects the to-do list.
func (s *Service) todoRevisionCurrent(ctx context.Context) string {
	views, known := s.todoRevisionViews()
	cfg, _ := s.settingsLastGood(ctx)
	labels := s.todoDirectionLabels(ctx, cfg)
	return s.todoRevisionFor(s.trevision.listRevision(), views, known, todoRevisionPrefsOf(cfg), labels)
}

// tagTodoRevision attaches a token only when the writes and stable view classes agree with the full answer.
// Both hashes use the settings and labels that produced the answer.
func (s *Service) tagTodoRevision(w http.ResponseWriter, revision todoListRevision, p todoProjection, prefs todoRevisionPrefs, labels map[string]string) {
	if revision != s.trevision.listRevision() {
		return
	}
	views := make([]todoRevisionView, 0, len(p.facts))
	for i := range p.facts {
		views = append(views, todoRevisionViewOf(p.facts[i].ID, todoClassOf(p.views[i])))
	}
	tag := s.todoRevisionFor(revision, views, true, prefs, labels)
	current, known := s.todoRevisionViews()
	if tag == s.todoRevisionFor(revision, current, known, prefs, labels) && revision == s.trevision.listRevision() {
		w.Header().Set(assistantwire.TodoRevisionHeader, tag)
	}
}

func todoRevisionMatches(lines []string, tag string) bool {
	for _, line := range lines {
		for _, candidate := range strings.Split(line, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || candidate == tag {
				return true
			}
		}
	}
	return false
}

func (s *Service) todoRevisionRead(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		// extensionRows has its own scoped projection, which this internal validator does not describe.
		apierr.WriteCode(w, http.StatusConflict, "todo_revision_unavailable", errors.New("revision unavailable for extension rows"))
		return
	}
	tag := s.todoRevisionCurrent(r.Context())
	writes := s.trevision.writes.Load()
	w.Header().Set("ETag", tag)
	w.Header().Set(assistantwire.TodoRevisionHeader, tag)
	w.Header().Set(assistantwire.TodoWriteSeqHeader, strconv.FormatUint(writes, 10))
	if todoRevisionMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	apierr.WriteJSON(w, struct {
		Revision     string `json:"revision"`
		TodoWriteSeq uint64 `json:"todo_write_seq,omitempty"`
	}{Revision: tag, TodoWriteSeq: writes})
}
