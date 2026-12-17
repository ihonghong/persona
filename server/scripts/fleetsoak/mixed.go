//go:build unix

package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/owndb"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A skewed fleet with offline roots and a task board. Only generated rows go
// into the soak's disposable database. The same driver runs against both trees.
const mixedEnv = "FLEETSOAK_MIXED"

const toolsPerBurst = 24
const toolTimeout = 20 * time.Second
const watchTimeout = 45 * time.Second

var mixedSizes = []int{388, 263, 227, 5, 2}

func seedMixed(ctx context.Context, home, database string) error {
	hub, err := db.Open(ctx, database, db.HubSet)
	if err != nil {
		return err
	}
	hub.Close()
	url, shared, err := owndb.BuiltinDatabase(ctx, home, database, owndb.ProvisionOwn, say)
	if err != nil {
		return err
	}
	if shared {
		return fmt.Errorf("missing soak manager database")
	}
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	_, err = c.Exec(ctx, `
 INSERT INTO node_sessions(machine_id,session_id,pane,launcher,cwd)
 SELECT 'soak0'||m, '0e00000'||m||'-0000-4000-8000-'||lpad(i::text,12,'0'),
        CASE WHEN m=1 AND i BETWEEN 8 AND 11 THEN '' ELSE 'w1:p'||i END, 'claude',
        CASE WHEN m=1 AND i BETWEEN 8 AND 11 THEN '/home/soak/.persona/assistant' ELSE '/home/soak/code/project-'||i%5 END
 FROM (VALUES (1,388),(2,263),(3,227),(4,5),(5,2)) sizes(m,total),generate_series(0,total-1) i;
 INSERT INTO session_views(machine_id,session_id)
 SELECT machine_id,session_id FROM node_sessions
 UNION ALL SELECT 'soak01','past-'||i FROM generate_series(1,91) i;
 -- The archive contains both rows still on the node and older, archive-only rows.
 -- Keep the changing rows out of it so the soak does not auto-restore the archive.
 INSERT INTO settings(key,value)
 SELECT 'sessions.archived',jsonb_object_agg('["'||machine||'","'||sid||'"]',
   jsonb_build_object('archived',i<=archived,'changed_at',now(),
     'session',jsonb_build_object('machine_id',machine,'session_id',sid,'status','done','agent','claude',
       'title','Completed task '||i,'last_text',repeat('sample ',100),'updated_at',now())))
 FROM (
   SELECT 'soak0'||m machine, i, archived,
     CASE WHEN i<=overlap THEN '0e00000'||m||'-0000-4000-8000-'||lpad((total-i)::text,12,'0')
          ELSE 'archive-'||i END sid
   FROM (VALUES (1,388,167,426,428),(2,263,192,211,214),(3,227,210,297,301),
                (4,5,2,133,135),(5,2,1,8,8)) data(m,total,overlap,archived,records),generate_series(1,records) i
 ) archive;
 CREATE TEMP TABLE roots AS
 SELECT 'soak0'||m machine, '0e00000'||m||'-0000-4000-8000-'||lpad(i::text,12,'0') sid,
 CASE WHEN m=1 AND i<8 THEN (ARRAY[8,7,7,7,4,4,3,1])[i+1]
 WHEN m=2 AND i=0 THEN 3 WHEN m=4 THEN 2 ELSE 1 END n
 FROM (VALUES (1,37),(2,5),(4,1)) sizes(m,total),generate_series(0,total-1) i;
 INSERT INTO logical_conversations(machine_id,session_id,history,epoch)
 SELECT machine,sid,'history',n FROM roots;
 INSERT INTO conversation_segments(id,logical_machine,logical_session,ordinal,machine_id,session_id,engine,source_history,seq_offset,state)
 SELECT sid||'-'||j, machine, sid, j, machine,
        CASE WHEN machine='soak01' AND right(sid,12)::int<8
             THEN CASE WHEN j=1 AND n>1 THEN sid ELSE sid||'-part-'||j END
             WHEN j=n THEN sid ELSE sid||'-part-'||j END,
        'claude', 'history', j-1,
 CASE WHEN j=n THEN 'active' ELSE 'retired' END FROM roots,generate_series(1,n) j;
 INSERT INTO conversation_switches(logical_machine,logical_session,operation_id,expected_epoch,source_segment,target_segment,request,phase)
 SELECT machine,sid,'move-'||j,j-1,sid||'-'||(j-1),sid||'-'||j,
        convert_to(json_build_object('note',repeat('sample ',92))::text,'UTF8'),'accepted'
 FROM roots,generate_series(2,n) j;
 INSERT INTO assistant_conversation_spaces(machine_id,session_id,space)
 SELECT machine,sid,'' FROM roots
 UNION ALL SELECT machine,sid||'-part-1','' FROM roots WHERE machine='soak01' AND right(sid,12)::int=7
 UNION ALL SELECT 'soak01','past-'||i,'' FROM generate_series(1,103) i;
 INSERT INTO settings(key,value)
 SELECT 'assistant',jsonb_build_object('machine_id','soak01','main',min(sid),'collaboration_roles',true,
 'leaders',to_jsonb((array_agg(sid ORDER BY sid))[2:7])) FROM roots WHERE machine='soak01'
 ON CONFLICT(key) DO UPDATE SET value=excluded.value;
 -- Only the latest window need be stored. The four live sources begin at 978.
 CREATE TEMP TABLE windows AS
 SELECT '0e000001-0000-4000-8000-'||lpad(i::text,12,'0') sid,
   CASE WHEN i BETWEEN 8 AND 11 THEN 978 WHEN i=0 THEN 124000
        WHEN i<=13 THEN 5900
        WHEN i<=83 THEN 1600 WHEN i<=160 THEN 231 ELSE 0 END tail
 FROM generate_series(0,207) i;
 INSERT INTO conversation_histories(machine_id,session_id,history,revision,tail_seq,coverage)
 SELECT 'soak01',sid,'history',978,tail,CASE WHEN tail=0 THEN '[]'::jsonb ELSE
   jsonb_build_array(jsonb_build_object('from',greatest(0,tail-39733),'through',tail)) END FROM windows;
 INSERT INTO conversation_items(machine_id,session_id,item_id,seq,position,payload,complete,source_bytes)
 SELECT machine_id,session_id,'item-'||j,j,0,payload,true,octet_length(payload) FROM conversation_histories
 CROSS JOIN LATERAL generate_series(greatest(1,tail_seq-39732),tail_seq) j
 CROSS JOIN LATERAL (
   SELECT convert_to(json_build_object('id','item-'||j,'seq',j,'ts','2026-01-01T00:00:00Z',
          'role','assistant','kind','text','text',repeat('sample ',CASE WHEN j%10=0 THEN 1500 ELSE 90 END))::text,'UTF8') payload
 ) items;
 ANALYZE conversation_items;
 INSERT INTO todos(id,title,notes,done_at,origin)
 SELECT 'task-'||i,'Review change '||i, (SELECT string_agg(md5(i::text||'-'||j),' ') FROM generate_series(1,86) j),
        CASE WHEN i>112 THEN now()-interval '2 days' WHEN i>38 THEN now()-interval '2 hours' END,
 CASE WHEN i IN (37,38) OR i>632 THEN '' ELSE '0e000001-0000-4000-8000-'||lpad((i%35)::text,12,'0') END
 FROM generate_series(1,648) i;
 INSERT INTO todo_agents(todo_id,machine_id,session_id,agent)
 SELECT 'task-'||(offset_id+i),'soak0'||m,'0e00000'||m||'-0000-4000-8000-'||lpad((CASE WHEN m=1 THEN 100 ELSE 5 END+i)::text,12,'0'),'claude'
 FROM (VALUES (1,12,0),(2,9,12),(3,5,21)) sizes(m,total,offset_id),generate_series(1,total) i;
 INSERT INTO todo_agents(todo_id,machine_id,session_id,agent,released_at)
 SELECT 'task-'||CASE WHEN i<=18 THEN i ELSE 39+(i-19)%610 END, 'soak0'||(1+i%3),'past-'||i,'claude',now() FROM generate_series(1,646) i;
 ANALYZE node_sessions;
 ANALYZE session_views;
 ANALYZE conversation_switches;
 ANALYZE conversation_segments;
 ANALYZE logical_conversations;
 ANALYZE assistant_conversation_spaces;
 ANALYZE todos;
 `)
	return err
}

// A fixed schedule keeps slow responses from reducing the offered load.
// Recovery stops node and tool traffic, leaving only read probes.
func mixedOffsets(minutes int, ramp bool, period time.Duration, count int, probe bool) []time.Duration {
	var offsets []time.Duration
	rates := []int{2}
	if ramp {
		rates = []int{1, 2, 3, 4, 0}
	}
	span := time.Duration(minutes) * time.Minute / time.Duration(len(rates))
	for stage, rate := range rates {
		if rate == 0 && probe {
			rate = 2
		}
		if rate == 0 {
			continue
		}
		for i := time.Duration(0); ; i++ {
			offset := i * period * 2 / time.Duration(rate*count)
			if offset >= span {
				break
			}
			offsets = append(offsets, time.Duration(stage)*span+offset)
		}
	}
	return offsets
}

// Use the same request offsets even when a previous response is slow.
func (o *options) mixedReads(ctx context.Context, start time.Time) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	f, err := os.Create(filepath.Join(o.out, "requests.csv"))
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := fmt.Fprintln(f, "scheduled_ms,route,elapsed_ms,success"); err != nil {
		return err
	}
	for _, route := range []struct {
		name, path string
		count      int
	}{
		{"sessions", "sessions?limit=10", 163},
		{"history", "sessions/soak01/" + sessionID(1, 8) + "/items?limit=100&lazy_images=1", 9},
		{"assistant", "assistant", 8}, {"revision", "todos/revision", 6}, {"inbox", "inbox", 5},
		{"todos", "todos?closed_limit=20&fields=list", 4}, {"shares", "review-shares", 3}, {"usage", "usage/windows", 3},
		{"segments", "assistant/conversations/" + sessionID(1, 0) + "/segments?machine_id=soak01", 3},
		{"roles", "model-roles", 2}, {"display", "agents/display-settings", 2},
		{"tree", "assistant/directions/tree?conversation_homes=1", 3}, {"model", "model-config", 2},
	} {
		probe := route.name == "tree" || route.name == "model" || route.name == "history" || route.name == "todos"
		for _, at := range mixedOffsets(o.minutes, o.ramp, time.Minute, route.count, probe) {
			wg.Go(func() {
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Until(start.Add(at))):
				}
				err := o.do(ctx, "GET", "/api/v1/"+route.path, nil, 45*time.Second)
				elapsed := time.Since(start.Add(at))
				mu.Lock()
				defer mu.Unlock()
				_, writeErr := fmt.Fprintf(f, "%d,%s,%d,%t\n", at.Milliseconds(), route.name, elapsed.Milliseconds(), err == nil)
				if err == nil {
					err = writeErr
				}
				if err != nil && first == nil {
					first = err
				}
			})
		}
	}
	wg.Wait()
	if first == nil {
		return ctx.Err()
	}
	return first
}

func mixedNode(ctx context.Context, p *rpc.Peer, n *fakeNode, interval time.Duration) {
	// Start from the sampler's marker, not node startup, so both binaries
	// receive exactly the same discovery bursts during the measured window.
	dir := os.Getenv(soakStatsEnv)
	var start time.Time
	for start.IsZero() {
		if fi, err := os.Stat(filepath.Join(dir, soakStartFile)); err == nil {
			start = fi.ModTime()
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	minutes, _ := strconv.Atoi(os.Getenv(mixedEnv))
	ramp, _ := strconv.ParseBool(os.Getenv("FLEETSOAK_RAMP"))
	bursts, _ := strconv.Atoi(os.Getenv("FLEETSOAK_BURSTS"))
	if hostNumber(n.host) == 1 {
		go watchTools(ctx, p, dir, start, bursts, toolOffsets(minutes, ramp, bursts))
	}
	shift := interval * time.Duration(hostNumber(n.host)) / 12
	f, err := os.Create(filepath.Join(dir, n.host+".csv"))
	if err != nil {
		return
	}
	defer f.Close()
	for _, at := range mixedOffsets(minutes, ramp, interval, 1, false) {
		at += shift
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(start.Add(at))):
		}
		if p.Notify("sessions.changed", rpc.Marshaled(n.change())) != nil {
			return
		}
		fmt.Fprintf(f, "%d,%d\n", at.Milliseconds(), time.Since(start).Milliseconds())
	}
}

// Keep the resident watch population constant. After the first list, poll with
// its revision, allowing for the manager's 30-second heartbeat. Cold bursts
// are a separate overload experiment and deliberately do not send a revision.
func toolOffsets(minutes int, ramp bool, bursts int) []time.Duration {
	if bursts > 0 {
		return mixedOffsets(minutes, ramp, time.Minute, bursts, false)
	}
	end := time.Duration(minutes) * time.Minute
	if ramp {
		end = end * 4 / 5
	}
	offsets := []time.Duration{0}
	for at := 2 * time.Second; at+30*time.Second <= end; at += 32 * time.Second {
		offsets = append(offsets, at)
	}
	return offsets
}

func watchTools(ctx context.Context, p *rpc.Peer, dir string, start time.Time, bursts int, offsets []time.Duration) {
	path := filepath.Join(dir, "tools.csv")
	f, err := os.CreateTemp(dir, "discoveries-*")
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		if f.Close() == nil {
			_ = os.Rename(f.Name(), path)
		}
	}()
	call := func(i int, at time.Duration, revision string, timeout time.Duration) string {
		q, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		req := mcpcatalog.Query(nil, sessionID(1, 100+i), false, false)
		req.Revision = revision
		var out assistantwire.MCPToolsReply
		err := p.Call(q, assistantwire.NodeMCPTools, req, &out)
		ok := err == nil && out.Revision != "" && (len(out.Tools) > 0 || revision != "" && out.Unchanged && out.Revision == revision)
		fmt.Fprintf(f, "%d,%d,%d,%t\n", at.Milliseconds(), i, time.Since(start.Add(at)).Milliseconds(), ok)
		return out.Revision
	}
	wait := func(at time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Until(start.Add(at))):
			return true
		}
	}
	if bursts == 0 {
		for i := range toolsPerBurst {
			wg.Go(func() {
				revision := ""
				for _, at := range offsets {
					if !wait(at) {
						return
					}
					revision = call(i, at, revision, watchTimeout)
				}
			})
		}
		return
	}
	for _, at := range offsets {
		at += min(time.Second/2, time.Minute/time.Duration(4*bursts))
		if !wait(at) {
			return
		}
		for i := range toolsPerBurst {
			wg.Go(func() { call(i, at, "", toolTimeout) })
		}
	}
}

// A node is a child process. Check its receipts before publishing a report,
// including the case where the node disconnected before the last burst.
func (o *options) checkMixed() error {
	wantChanges := mixedOffsets(o.minutes, o.ramp, o.interval, 1, false)
	for machine := 1; machine <= o.machines; machine++ {
		name := machineID(machine)
		f, err := os.Open(filepath.Join(o.stats, name+".csv"))
		if err != nil {
			return err
		}
		records, err := csv.NewReader(f).ReadAll()
		f.Close()
		if err != nil {
			return err
		}
		if len(records) != len(wantChanges) {
			return fmt.Errorf("%s sent %d of %d list changes", name, len(records), len(wantChanges))
		}
	}

	f, err := os.Open(filepath.Join(o.stats, "tools.csv"))
	if err != nil {
		return err
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return err
	}
	want := len(toolOffsets(o.minutes, o.ramp, o.bursts)) * toolsPerBurst
	if len(records) != want {
		return fmt.Errorf("got %d of %d tool discovery replies", len(records), want)
	}
	for _, row := range records {
		if len(row) != 4 || row[3] != "true" {
			return fmt.Errorf("failed tool discovery: %v", row)
		}
	}
	return nil
}
