package codexhistory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// ErrChanged means a turn the file already has is not in the database as it
// was (the App rolled the chat back).
var ErrChanged = errors.New("a written turn changed")

// WriteResult reports the last turn written (rollout_ordinal; the mark's when
// none was), its turn_id and status in the database.
type WriteResult = writeResult

type writeResult struct {
	Turn   int64
	TurnID string
	Status string
}

// ProjectItem maps one App thread item JSON to the transcript item value.
type ProjectItem func(kind string, raw []byte, recordedTime bool) any

// Program resolves the sqlite3 executable the writer runs.
type Program func() (string, error)

// WriteDeps are the node-provided capabilities the writer needs.
type WriteDeps = writeDeps

type writeDeps struct {
	ResolveProgram Program
	OpenRollout    RolloutOpener
	ProjectItem    ProjectItem
}

// envelope is the outer rollout line. encoding/json sorts map keys, so the
// historical map envelope serialized payload,timestamp,type; the struct fields
// are declared in that exact order to keep bytes identical.
type envelope struct {
	Payload   any    `json:"payload"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
}

type sessionMetaPayload struct {
	Cwd        string `json:"cwd"`
	ID         string `json:"id"`
	Originator string `json:"originator"`
	Source     string `json:"source"`
}

type taskStartedPayload struct {
	TurnID string `json:"turn_id"`
	Type   string `json:"type"`
}

type closingPayload struct {
	DurationMs *int64 `json:"duration_ms,omitempty"`
	Error      any    `json:"error,omitempty"`
	TurnID     string `json:"turn_id"`
	Type       string `json:"type"`
}

type itemCompletedPayload struct {
	Item any    `json:"item"`
	Type string `json:"type"`
}

type errorMessage struct {
	Message string `json:"message"`
}

// Write writes thread t's turns to path: when grow, those after the mark's last
// turn appended (that turn must still be the first the database gives, as it
// was: else ErrChanged); otherwise all of them as a new file through a temp
// rename beginning with session_meta, and no file when no turn finished.
func Write(ctx context.Context, db string, t Thread, path string, mark Mark, grow bool, deps WriteDeps) (WriteResult, error) {
	res := WriteResult{Turn: -1}
	if grow {
		res = WriteResult{Turn: mark.Turn, TurnID: mark.TurnID, Status: mark.Status}
	}
	sqlite, err := deps.ResolveProgram()
	if err != nil {
		return res, err
	}
	if !nodeclient.ValidSessionID(t.ID) {
		return res, fmt.Errorf("bad thread id")
	}
	// The output first: a process once started is always waited for.
	var file *os.File
	if grow {
		file, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	} else {
		file, err = os.CreateTemp(filepath.Dir(path), ".write-*")
	}
	if err != nil {
		return res, err
	}
	defer func() {
		file.Close()
		if !grow {
			os.Remove(file.Name()) // close first: Windows cannot remove the open temporary file
		}
	}()
	w := bufio.NewWriterSize(file, 256<<10)
	line := func(at time.Time, typ string, payload any) {
		b, _ := json.Marshal(envelope{Payload: payload, Timestamp: at.UTC().Format(time.RFC3339Nano), Type: typ})
		w.Write(b)
		w.WriteByte('\n')
	}

	from := int64(-1)
	if grow {
		from = mark.Turn // read again: it must still be the turn written
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// One query, one snapshot: each turn (in order) with its items (in order); the mark's turn, read again only to see it
	// is as it was, without its items. Every value is one line: JSON escapes control characters within its strings, so
	// neither the separator nor a newline appears in one, and the line breaks it may have between values are blanked.
	oneLine := func(col string) string {
		return `REPLACE(REPLACE(COALESCE(` + col + `, ''), char(10), ' '), char(13), ' ')`
	}
	cte, err := TurnsSQL(filepath.Dir(db), t, deps.OpenRollout)
	if err != nil {
		return res, err
	}
	q := cte + fmt.Sprintf(`SELECT t.history_ordinal, t.turn_id, t.status, COALESCE(t.duration_ms, -1), `+oneLine("t.error_json")+`, `+
		`COALESCE(i.created_at_ms, 0), COALESCE(i.item_type, ''), `+oneLine("i.item_json")+` FROM history t `+
		`LEFT JOIN thread_items i ON i.thread_id = t.thread_id AND i.turn_id = t.turn_id AND t.history_ordinal > %d `+
		`WHERE t.history_ordinal >= %d ORDER BY t.history_ordinal, i.rollout_ordinal`, from, from)
	cmd := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-noheader", "-list", "-separator", "\x1f", "-cmd", ".timeout 2000", sqlitecli.Target(db), q)
	sqlitecli.HideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	if err := cmd.Start(); err != nil {
		return res, err
	}

	type turn struct {
		ordinal     int64
		id, status  string
		durationMs  int64
		errJSON     string
		last        time.Time
		final, done bool     // done: written before (the mark's turn)
		held        [][2]any // a turn not finished: its items, written only once a later turn shows it ended
		heldStart   time.Time
	}
	metaWritten := grow
	startTurn := func(c *turn, at time.Time) {
		if !metaWritten {
			line(at, "session_meta", sessionMetaPayload{Cwd: t.Cwd, ID: t.ID, Originator: "Codex Desktop", Source: "vscode"})
			metaWritten = true
		}
		line(at, "event_msg", taskStartedPayload{TurnID: c.id, Type: "task_started"})
	}
	closeTurn := func(c *turn, aborted bool) {
		closing := closingPayload{TurnID: c.id, Type: "task_complete"}
		switch {
		case aborted || c.status == "interrupted":
			closing.Type = "turn_aborted"
		case c.status == "failed":
			if json.Valid([]byte(c.errJSON)) {
				closing.Error = json.RawMessage(c.errJSON)
			} else {
				closing.Error = errorMessage{Message: "The turn failed."}
			}
		}
		if c.durationMs >= 0 && closing.Type == "task_complete" {
			d := c.durationMs
			closing.DurationMs = &d
		}
		line(c.last, "event_msg", closing)
		res.Turn, res.TurnID, res.Status = c.ordinal, c.id, c.status
	}
	// ended: c is followed by a later turn, so it is over.
	ended := func(c *turn) {
		switch {
		case c == nil || c.done:
		case c.final:
			closeTurn(c, false)
		default:
			startTurn(c, c.heldStart)
			for _, it := range c.held {
				line(it[0].(time.Time), "event_msg", itemCompletedPayload{Item: it[1], Type: "item_completed"})
			}
			closeTurn(c, true)
		}
	}
	at := time.UnixMilli(t.UpdatedAtMs)
	if t.Paginated && !grow {
		originator := "Codex"
		if t.Source == "vscode" {
			originator = "Codex Desktop"
		}
		line(at, "session_meta", sessionMetaPayload{Cwd: t.Cwd, ID: t.ID, Originator: originator, Source: t.Source})
		metaWritten = true
	}
	var cur *turn
	changed := false
	r := bufio.NewReaderSize(stdout, 1<<20)
	var readErr error
	for !changed {
		row, err := r.ReadBytes('\n')
		if parts := strings.SplitN(strings.TrimSuffix(string(row), "\n"), "\x1f", 8); len(parts) == 8 {
			ordinal, _ := strconv.ParseInt(parts[0], 10, 64)
			ms, _ := strconv.ParseInt(parts[5], 10, 64)
			if ms > 0 {
				at = time.UnixMilli(ms)
			}
			if cur == nil || cur.ordinal != ordinal {
				if grow && cur == nil && (ordinal != mark.Turn || parts[1] != mark.TurnID || parts[2] != mark.Status) {
					changed = true
					continue
				}
				ended(cur)
				dur, _ := strconv.ParseInt(parts[3], 10, 64)
				status := parts[2]
				cur = &turn{ordinal: ordinal, id: parts[1], status: status, durationMs: dur, errJSON: parts[4], last: at, heldStart: at,
					final: status == "completed" || status == "failed" || status == "interrupted", done: grow && cur == nil}
				if cur.final && !cur.done {
					startTurn(cur, at)
				}
			}
			cur.last = at
			if item := deps.ProjectItem(parts[6], []byte(parts[7]), ms > 0); item != nil && !cur.done {
				if cur.final {
					line(at, "event_msg", itemCompletedPayload{Item: item, Type: "item_completed"})
				} else {
					cur.held = append(cur.held, [2]any{at, item})
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				readErr = err
			}
			break
		}
	}
	if changed || readErr != nil {
		cancel() // the rest of the query is not needed
	}
	waitErr := cmd.Wait()
	switch {
	case changed:
		return res, ErrChanged
	case readErr != nil:
		return res, readErr
	case waitErr != nil:
		return res, fmt.Errorf("%v: %s", waitErr, strings.TrimSpace(stderr.String()))
	case grow && cur == nil:
		return res, ErrChanged // the mark's turn is gone
	}
	if cur != nil && !cur.done && cur.final {
		closeTurn(cur, false) // the last turn while it still runs is left for later
	} else if cur != nil && !cur.done && t.IncludeRunning {
		// Terminal CLIs have no separate live stream. Include their stored current items
		// without inventing a completion; the next revision rebuilds this snapshot.
		startTurn(cur, cur.heldStart)
		for _, it := range cur.held {
			line(it[0].(time.Time), "event_msg", itemCompletedPayload{Item: it[1], Type: "item_completed"})
		}
		res.Turn, res.TurnID, res.Status = cur.ordinal, cur.id, cur.status
	}
	if err := w.Flush(); err != nil {
		return res, err
	}
	if err := file.Close(); err != nil {
		return res, err
	}
	switch {
	case grow: // appended
		return res, nil
	case res.Turn < 0 && !t.Paginated: // an App-only chat without a completed turn keeps its previous behavior
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return res, err
		}
		return res, nil
	}
	return res, os.Rename(file.Name(), path)
}
