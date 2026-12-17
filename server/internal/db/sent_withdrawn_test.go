package db

import (
	"encoding/json"
	"testing"
)

// A message Claude Code took back before answering it (#24231): the node's echo record says so (its `withdrawn`
// time), the hub stores that record as it is, and the send stays delivered. It went into the terminal, and every hub
// version reads delivered as "never type a retry of this id again". A new state value would be taken for an unclaimed
// send by an older hub after a rollback, which would type the retry again (docs/protocol/rolling-upgrade-compatibility.md
// "Withdrawn messages").
func TestWithdrawnEchoKeepsTheSendDelivered(t *testing.T) {
	for _, tc := range []struct {
		name string
		sets Sets
	}{
		{"hub", HubSet},
		{"manager", ManagerSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d, err := Attach(ctx, freshDatabase(t), tc.sets)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(d.Close)
			if err := d.migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if state, err := d.ClaimSend(ctx, "m1", "box", "s1"); err != nil || state != "" {
				t.Fatalf("claim: %q %v", state, err)
			}
			if err := d.SettleSend(ctx, "m1", SendStateDelivered); err != nil {
				t.Fatal(err)
			}
			for _, echo := range []string{
				`{"session_id":"s1","client_msg_id":"m1","line":"u2"}`,
				`{"session_id":"s1","client_msg_id":"m1","line":"u2","withdrawn":"2026-12-06T10:00:00Z"}`,
			} {
				if err := d.RecordEcho(ctx, "m1", "box", json.RawMessage(echo)); err != nil {
					t.Fatal(err)
				}
			}
			var state, withdrawn string
			if err := d.pool.QueryRow(ctx, `SELECT state, coalesce(echo->>'withdrawn', '') FROM sent_messages
				WHERE client_msg_id = 'm1'`).Scan(&state, &withdrawn); err != nil {
				t.Fatal(err)
			}
			if state != SendStateDelivered || withdrawn == "" {
				t.Fatalf("state %q, withdrawn %q: want delivered with the withdrawal kept", state, withdrawn)
			}
			// What any hub's send path does with a retry of the id: it reads delivered (hub/send.go), never retypes.
			if again, err := d.ClaimSend(ctx, "m1", "box", "s1"); err != nil || again != SendStateDelivered {
				t.Fatalf("a retry claims %q %v", again, err)
			}
			// Handed back to a node that started again, with the withdrawal.
			echoes, err := d.Echoes(ctx, "box")
			if err != nil || len(echoes) != 1 {
				t.Fatalf("echoes: %v %v", echoes, err)
			}
			var back struct {
				Withdrawn string `json:"withdrawn"`
			}
			if json.Unmarshal(echoes[0], &back) != nil || back.Withdrawn == "" {
				t.Fatalf("handed back without the withdrawal: %s", echoes[0])
			}
		})
	}
}

// Each echo is written asynchronously. A withdrawal can finish before its
// original notice, with or without an already confirmed transcript line.
func TestSentEchoReorderedWithdrawal(t *testing.T) {
	d, ctx := open(t), t.Context()
	const at = "2026-12-01T12:00:00Z"
	const newer = "2026-12-01T12:00:07Z"
	type record struct {
		Session   string `json:"session_id"`
		ID        string `json:"client_msg_id"`
		SentAt    string `json:"sent_at,omitempty"`
		Line      string `json:"line,omitempty"`
		Withdrawn string `json:"withdrawn,omitempty"`
	}
	post := func(r record) {
		t.Helper()
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.RecordEcho(ctx, r.ID, "box", raw); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want record) {
		t.Helper()
		rows, err := d.Echoes(ctx, "box")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			var got record
			if err := json.Unmarshal(row, &got); err != nil {
				t.Fatal(err)
			}
			if got.ID == want.ID {
				if got != want {
					t.Errorf("restored %+v, want %+v", got, want)
				}
				if state, err := d.ClaimSend(ctx, want.ID, "box", "s"); err != nil || state != SendStateDelivered {
					t.Errorf("delivery state %q, err %v", state, err)
				}
				return
			}
		}
		t.Errorf("receipt missing for %s", want.ID)
	}
	claim := func(id, stamp string) record {
		t.Helper()
		if state, err := d.ClaimSend(ctx, id, "box", "s"); err != nil || state != "" {
			t.Fatalf("claim %q, err %v", state, err)
		}
		if err := d.SettleSend(ctx, id, SendStateDelivered); err != nil {
			t.Fatal(err)
		}
		return record{Session: "s", ID: id, SentAt: stamp}
	}
	withdraw := func(r record) record { r.Withdrawn = "2026-12-01T12:00:05Z"; return r }
	for _, stamp := range []string{at, "", "invalid"} {
		queued := claim("queue-"+stamp, stamp)
		post(withdraw(queued))
		post(queued)
		check(withdraw(queued))
		// A delayed runtime flush can still confirm that a queued input landed.
		matched := queued
		matched.Line = "u1"
		post(matched)
		post(withdraw(queued))
		check(matched)
		post(withdraw(matched))
		post(matched)
		check(withdraw(matched))
	}
	previous := claim("retry", at)
	retry := previous
	retry.SentAt = newer
	post(previous)
	post(retry)
	// Replaying an old expectation first must not reset the attempt clock.
	post(previous)
	check(retry)
	post(withdraw(previous))
	check(retry)

	// The same instant can be represented with another UTC offset. The
	// original withdrawal still applies in that case.
	same := claim("zone", at)
	post(withdraw(same))
	alternate := same
	alternate.SentAt = "2026-12-01T13:00:00+01:00"
	post(alternate)
	check(withdraw(same))
	// A different attempt must not inherit the old withdrawal.
	next := same
	next.SentAt = newer
	post(next)
	check(next)
}
