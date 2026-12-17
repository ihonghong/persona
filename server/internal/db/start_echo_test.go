package db

import (
	"encoding/json"
	"testing"
	"time"
)

func startEchoFixture(t *testing.T, session, id, line string, at time.Time) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_start": true, "session_id": session, "client_msg_id": id, "sent_at": at, "after_seq": 0, "text": "inspect report", "line": line})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStartEchoWithoutSendClaim(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Add(-time.Minute)
	expected := startEchoFixture(t, "s", "first", "", at)
	found := startEchoFixture(t, "s", "first", "u1", at)
	for i, raw := range []json.RawMessage{expected, found, expected} {
		if err := d.RecordEcho(ctx, "first", "box", raw); err != nil {
			t.Fatal(err)
		}
		rows, err := d.Echoes(ctx, "box")
		if err != nil || len(rows) != 1 {
			t.Fatalf("lost initial echo on update %d, rows=%d err=%v", i, len(rows), err)
		}
		var e struct {
			Line  string `json:"line"`
			Start bool   `json:"session_start"`
		}
		if err := json.Unmarshal(rows[0], &e); err != nil || !e.Start || (i > 0 && e.Line != "u1") {
			t.Fatal("found line or origin lost")
		}
	}
	if state, err := d.SendState(ctx, "first"); err != nil || state != "" {
		t.Fatal("a start created a send receipt")
	}
	if rows, err := d.Echoes(ctx, "other"); err != nil || len(rows) != 0 {
		t.Fatal("echo handed to another machine")
	}
	if state, err := d.ClaimSend(ctx, "first", "box", "s"); err != nil || state != "" {
		t.Fatal("a start claimed the ordinary send ID")
	}
}

func TestStartEchoScopeAndLifetime(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Add(-time.Minute)
	write := func(box, id string, b json.RawMessage) {
		t.Helper()
		if err := d.RecordEcho(ctx, id, box, b); err != nil {
			t.Fatal(err)
		}
	}
	check := func(machine string, want map[string]string) {
		t.Helper()
		rows, err := d.Echoes(ctx, machine)
		if err != nil || len(rows) != len(want) {
			t.Fatalf("rows=%d want=%d err=%v", len(rows), len(want), err)
		}
		for _, row := range rows {
			var v struct {
				Session string `json:"session_id"`
				Line    string `json:"line"`
			}
			if err := json.Unmarshal(row, &v); err != nil {
				t.Fatal(err)
			}
			if val, ok := want[v.Session]; !ok || v.Line != val {
				t.Fatal("wrong scope or line")
			}
			delete(want, v.Session)
		}
	}
	write("a", "id", startEchoFixture(t, "s", "other", "u1", now))
	write("a", "id", startEchoFixture(t, "", "id", "u1", now))
	write("a", "id", startEchoFixture(t, "s", "id", "u1", time.Time{}))
	write("a", "old", startEchoFixture(t, "old", "old", "old", now.Add(-48*time.Hour)))
	check("a", nil)
	write("a", "id", startEchoFixture(t, "s", "id", "live", now))
	write("a", "id", startEchoFixture(t, "s", "id", "native", now))
	write("a", "id", startEchoFixture(t, "s", "id", "wrong", now.Add(time.Second)))
	write("a", "id", startEchoFixture(t, "second", "id", "second line", now))
	write("b", "id", startEchoFixture(t, "s", "id", "other machine", now))
	check("a", map[string]string{"s": "native", "second": "second line"})
	check("b", map[string]string{"s": "other machine"})
	if _, err := d.pool.Exec(ctx, `UPDATE session_start_echoes SET created_at = now() - interval '2 days' WHERE session_id = 'second'`); err != nil {
		t.Fatal(err)
	}
	check("a", map[string]string{"s": "native"})
	if err := d.CleanupClientOps(ctx, now.AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM session_start_echoes`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("cleanup count=%d err=%v", count, err)
	}
	if _, err := d.ClaimSend(ctx, "id", "a", "s"); err != nil {
		t.Fatal(err)
	}
	ordinary := json.RawMessage(`{"session_id":"s","client_msg_id":"id","line":"send line"}`)
	write("a", "id", ordinary)
	write("a", "id", startEchoFixture(t, "s", "id", "another", now))
	check("a", map[string]string{"s": "send line"})
	check("b", map[string]string{"s": "other machine"})
	if state, err := d.SendState(ctx, "id"); err != nil || state != SendStateSending {
		t.Fatal("start overwrote the send state")
	}
}

func TestStartEchoManagerOnly(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.RecordEcho(ctx, "first", "a", startEchoFixture(t, "s", "first", "u1", time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	if rows, err := d.Echoes(ctx, "a"); err != nil || len(rows) != 0 {
		t.Fatalf("manager-only rows=%d err=%v", len(rows), err)
	}
}

func TestStartEchoReorderedWithdrawal(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Add(-time.Minute)
	send := func(line string, withdrawn bool) {
		raw := startEchoFixture(t, "session", "first", line, at)
		if withdrawn {
			var v map[string]json.RawMessage
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			v["withdrawn"], _ = at.Add(10 * time.Second).MarshalJSON()
			raw, _ = json.Marshal(v)
		}
		if err := d.RecordEcho(ctx, "first", "box", raw); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string, withdrawn bool) {
		t.Helper()
		rows, err := d.Echoes(ctx, "box")
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows=%d err=%v", len(rows), err)
		}
		var got struct {
			Line      string
			Withdrawn time.Time
		}
		if err := json.Unmarshal(rows[0], &got); err != nil || got.Line != want || !got.Withdrawn.IsZero() != withdrawn {
			t.Errorf("want line %q withdrawn %t, got %+v: %v", want, withdrawn, got, err)
		}
	}
	send("", true)
	send("", false)
	check("", true)
	// A real line supersedes an unmatched withdrawal when the runtime
	// flushes its queue late. A delayed empty notice cannot undo that.
	send("u1", false)
	send("", true)
	check("u1", false)
	send("u1", true)
	send("u1", false)
	check("u1", true)
}
