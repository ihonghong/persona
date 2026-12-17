package agentdelivery_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

var processTemplate struct {
	sync.Mutex
	dsn string
}

func processDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	processTemplate.Lock()
	if processTemplate.dsn == "" {
		dsn, err := dbtest.Template(ctx, base)
		if err != nil {
			processTemplate.Unlock()
			t.Fatal(err)
		}
		database, err := db.Open(ctx, dsn, db.AllSets)
		if err != nil {
			processTemplate.Unlock()
			t.Fatal(err)
		}
		database.Close()
		processTemplate.dsn = db.DatabaseName(dsn)
	}
	template := processTemplate.dsn
	processTemplate.Unlock()
	dsn, err := dbtest.Copy(ctx, base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := dbtest.Return(dbtest.ForTest(ctx, t.Name()), base, dsn); err != nil {
			t.Logf("return test database: %v", err)
		}
	})
	return dsn
}

type processSender struct {
	database *db.DB
	effects  string
	crash    bool
	outcome  string
}

func (s *processSender) send(ctx context.Context, id string) error {
	if s.crash && s.outcome == "before_send" {
		os.Exit(23) // the manager dies immediately before the hub takes the send
	}
	state, err := s.database.ClaimSend(ctx, id, "box", "s1")
	if err != nil {
		return err
	}
	if state == "delivered" {
		return nil
	}
	if state != "" {
		return errors.New("delivery unknown")
	}
	f, err := os.OpenFile(s.effects, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(id + "\n")
	_ = f.Close()
	if err != nil {
		return err
	}
	if s.crash && s.outcome == "sending" {
		os.Exit(23)
	}
	state = "delivered"
	if s.outcome == "unknown" {
		state = "unknown"
	}
	if err := s.database.SettleSend(ctx, id, state); err != nil {
		return err
	}
	if s.crash {
		os.Exit(23) // accepted, before manager acknowledgement
	}
	return nil
}

func TestModelRetryProcessRestart(t *testing.T) {
	for _, name := range []string{"agent", "assistant"} {
		for _, outcome := range []string{"before_send", "pending", "delivered", "unknown", "sending"} {
			t.Run(name+"/"+outcome, func(t *testing.T) { runDeliveryProcessRestart(t, "transient", name, outcome) })
		}
	}
}

func TestWorkWakeProcessRestart(t *testing.T) {
	for _, kind := range []string{"ordinary", "quota"} {
		for _, outcome := range []string{"before_send", "pending", "delivered", "unknown", "sending"} {
			t.Run(kind+"/"+outcome, func(t *testing.T) { runDeliveryProcessRestart(t, kind, "agent", outcome) })
		}
	}
}

func TestReanswerProcessRestart(t *testing.T) {
	for _, outcome := range []string{"before_send", "pending", "delivered", "unknown", "sending"} {
		t.Run(outcome, func(t *testing.T) { runDeliveryProcessRestart(t, "reanswer", "agent", outcome) })
	}
}

func runDeliveryProcessRestart(t *testing.T, kind, name, outcome string) {
	t.Helper()
	dsn := processDatabase(t)
	dir := t.TempDir()
	turn := strconv.FormatInt(time.Now().UnixNano(), 10)
	first := "seed-crash"
	if outcome == "pending" {
		first = "seed"
	}
	phases := []string{first, "recover", "recover", "stop", "cancelled"}
	if kind == "reanswer" {
		phases = []string{first, "recover", "recover"}
	}
	for _, phase := range phases {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAgentDeliveryProcessHelper$", "-test.v")
		cmd.Env = append(os.Environ(), "AGENTDELIVERY_DSN="+dsn, "AGENTDELIVERY_PHASE="+phase,
			"AGENTDELIVERY_EFFECTS="+filepath.Join(dir, "effects"), "AGENTDELIVERY_KIND="+kind,
			"AGENTDELIVERY_NAME="+name, "AGENTDELIVERY_TURN="+turn, "AGENTDELIVERY_OUTCOME="+outcome)
		out, err := cmd.CombinedOutput()
		cancel()
		if phase == "seed-crash" {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 23 {
				t.Fatalf("crash phase: %v\n%s", err, out)
			}
		} else if err != nil {
			t.Fatalf("%s: %v\n%s", phase, err, out)
		}
	}
}

func TestAgentDeliveryProcessHelper(t *testing.T) {
	phase := os.Getenv("AGENTDELIVERY_PHASE")
	if phase == "" {
		t.Skip("subprocess helper")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, os.Getenv("AGENTDELIVERY_DSN"), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	sender := &processSender{database: database, effects: os.Getenv("AGENTDELIVERY_EFFECTS"),
		crash: phase == "seed-crash", outcome: os.Getenv("AGENTDELIVERY_OUTCOME")}
	if os.Getenv("AGENTDELIVERY_KIND") == "reanswer" {
		testReanswerProcess(t, sender, phase)
		return
	}
	testWakeProcess(t, database, sender, phase)
}

func processWakeRow(ctx context.Context, database *db.DB) (db.SessionWork, bool) {
	rows, err := database.SessionWorks(ctx, time.Time{})
	if err != nil {
		return db.SessionWork{}, false
	}
	for _, row := range rows {
		if row.MachineID == "box" && row.SessionID == "s1" {
			return row, true
		}
	}
	return db.SessionWork{}, false
}

func testWakeProcess(t *testing.T, database *db.DB, sender *processSender, phase string) {
	t.Helper()
	ctx := context.Background()
	turnNS, err := strconv.ParseInt(os.Getenv("AGENTDELIVERY_TURN"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	turn := time.Unix(0, turnNS).UTC()
	kind := os.Getenv("AGENTDELIVERY_KIND")
	if phase == "seed" || phase == "seed-crash" {
		due := turn.Add(5 * time.Minute)
		e := db.SessionWork{MachineID: "box", SessionID: "s1", TurnAt: turn, WakeAt: &due, UpdatedAt: turn,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, WakeAt: due}}
		switch kind {
		case "ordinary":
		case "quota":
			e.Work.ResetsAt = turn.Add(time.Minute)
		case "transient":
			e.Work.On = proto.WaitTransient
			e.Work.Max = 4
		default:
			t.Fatalf("unknown wake kind %q", kind)
		}
		if err := database.PutSessionWork(ctx, e); err != nil {
			t.Fatal(err)
		}
		if phase == "seed" {
			return
		}
	}
	e, ok := processWakeRow(ctx, database)
	if !ok {
		t.Fatal("pending work not loaded")
	}
	deliveryKind := "woke"
	if kind == "quota" {
		deliveryKind = "limit_continued"
	} else if kind == "transient" {
		deliveryKind = "continued"
	}
	if phase == "stop" {
		e.WakeAt, e.Work.WakeAt = nil, time.Time{}
		e.Work.RetiredAt, e.Work.RetiredTurnAt, e.UpdatedAt = time.Now().UTC(), e.TurnAt, time.Now().UTC()
		if err := database.PutSessionWork(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	current := func() (db.SessionWork, bool) { return processWakeRow(ctx, database) }
	update := func(apply func(db.SessionWork, bool) (db.SessionWork, bool)) {
		row, ok := processWakeRow(ctx, database)
		next, write := apply(row, ok)
		if !write {
			return
		}
		if _, err := database.PutSessionWorkIfWakeDue(ctx, next); err != nil {
			t.Errorf("save work: %v", err)
		}
	}
	var wg sync.WaitGroup
	if e.WakeAt != nil && phase != "stop" {
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				attempt := e
				if deliveryKind == "woke" {
					attempt.Wakes++
				} else {
					attempt.Retries++
				}
				_, _, _ = agentdelivery.DeliverWake(ctx, attempt, deliveryKind, time.Now().Add(time.Hour), false, "", current, update, sender.send)
			}()
		}
	}
	wg.Wait()
	if got := processEffectCount(t, sender.effects); got != 1 {
		t.Fatalf("side effects=%d", got)
	}
	got, ok := processWakeRow(ctx, database)
	if !ok {
		t.Fatal("work row missing after delivery")
	}
	uncertain := sender.outcome == "unknown" || sender.outcome == "sending"
	if phase == "recover" && uncertain {
		if got.WakeAt == nil {
			t.Fatal("uncertain send lost pending retry")
		}
		return
	}
	if got.WakeAt != nil {
		t.Fatalf("retry remains pending after %s: %+v", phase, got)
	}
	if (phase == "stop" || phase == "cancelled") && got.Work.RetiredAt.IsZero() {
		t.Fatal("cancellation was not retained")
	}
}

func testReanswerProcess(t *testing.T, sender *processSender, phase string) {
	t.Helper()
	if phase == "seed" {
		return
	}
	var reservations agentdelivery.Reservations
	key := agentdelivery.ReanswerKey("ix_reanswer_process", "canonical answer")
	deliver := func() error { return sender.send(context.Background(), agentdelivery.ReanswerMessageID(key)) }
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = reservations.Do(key, deliver)
		}()
	}
	wg.Wait()
	if got := processEffectCount(t, sender.effects); got != 1 {
		t.Fatalf("side effects=%d", got)
	}
}

func processEffectCount(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ch := range b {
		if ch == '\n' {
			n++
		}
	}
	return n
}
