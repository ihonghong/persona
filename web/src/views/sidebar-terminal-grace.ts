import { useEffect, useLayoutEffect, useMemo, useReducer, useRef } from "react";
import { sessionSource } from "../lib/agent-groups";
import { activityOf } from "../lib/format";
import { agentKey } from "../lib/pins";
import type { Machine, Session } from "../lib/types";

const TRANSIENT_TERMINAL_GRACE_MS = 15_000;

type Observation = { live: Session; expires?: number };

// A scan can miss a pane while the session continues to receive updates. Keep the
// terminal placement and activity, but let the current row supply its title, etc.
function withTerminal(s: Session, live: Session): Session {
  return {
    ...s,
    pane_id: live.pane_id,
    space_id: live.space_id, space_name: live.space_name, space_kind: live.space_kind,
    space_role: live.space_role, space_index: live.space_index,
    slot_id: live.slot_id, slot_name: live.slot_name, slot_index: live.slot_index,
    status: live.status, state: live.state,
    // A new request for the user must still surface while the pane is missing.
    view: s.view?.counted ? s.view : live.view,
    source_kind: live.source_kind, capabilities: live.capabilities,
  };
}

export function useSidebarTerminalGrace(rows: Session[], machines: Machine[], snapshot: boolean) {
  const committed = useRef(new Map<string, Observation>());
  const [revision, expire] = useReducer((n: number) => n + 1, 0);
  const result = useMemo(() => {
    const now = Date.now();
    const online = new Map(machines.map((m) => [m.id, m.online]));
    const next = new Map<string, Observation>();
    const held = new Set<Session>();
    const disconnected = new Set<string>();
    let deadline = Infinity;
    const sessions: Session[] = [];
    for (const s of rows) {
      if (s.deleted || s.archived) continue;
      const source = sessionSource(s);
      const connected = online.get(s.machine_id);
      if (snapshot || connected === undefined || (source && source !== "terminal")) {
        sessions.push(s);
        continue;
      }
      const key = agentKey(s);
      if (connected && source === "terminal" && activityOf(s) !== "offline") {
        next.set(key, { live: s });
        sessions.push(s);
        continue;
      }
      const previous = committed.current.get(key);
      // Start at the first miss. Neither a repeated miss nor a change of cause extends it.
      const expires = previous?.expires ?? now + TRANSIENT_TERMINAL_GRACE_MS;
      if (!previous || now >= expires) {
        sessions.push(s);
        continue;
      }
      next.set(key, { live: previous.live, expires });
      deadline = Math.min(deadline, expires);
      const row = withTerminal(s, previous.live);
      sessions.push(row);
      if (!connected) {
        held.add(row);
        disconnected.add(s.machine_id);
      }
    }
    // Group builders split the already selected sessions again by machine availability.
    const groupMachines = disconnected.size
      ? machines.map((m) => disconnected.has(m.id) ? { ...m, online: true } : m)
      : machines;
    return { sessions, groupMachines, held, next, deadline };
  }, [rows, machines, snapshot, revision]);

  // Only committed renders can seed a later hold. Rebuilding from the visible rows
  // forgets removed sessions immediately, even if the same key comes back offline.
  useLayoutEffect(() => { committed.current = result.next; }, [result]);
  useEffect(() => {
    if (!Number.isFinite(result.deadline)) return;
    const timer = window.setTimeout(expire, Math.max(0, result.deadline - Date.now()));
    return () => window.clearTimeout(timer);
  }, [result.deadline]);
  return result;
}
