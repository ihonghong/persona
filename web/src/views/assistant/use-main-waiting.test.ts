import { expect, it } from "vitest";
import type { Direction } from "../../lib/direction-tree";
import type { Interaction } from "../../lib/types";
import { mainDirectionCounts } from "./use-main-waiting";

const approval: Interaction = { id: "one-question", machine_id: "studio", session_id: "garden-worker", kind: "question" };
const secretary: Direction = {
  id: "main", name: "", secretary: true, running: true,
  counts: { working: 0, needs_you: 2, stuck: 0, review: 1, user_check: 1 },
  tasks: [
    { id: "garden", title: "Choose the planters", state: "needs_you", agents: [{ ...approval, title: "Compare planters", state: "needs_you" }] },
    { id: "seeds", title: "Pick seeds", state: "needs_you" },
  ],
};

it("counts a shared task and its mirrored approval once alongside separate direct requests", () => {
  const garden = { id: "garden", title: "Choose the planters", created_at: "2026-12-09T10:00:00Z", updated_at: "2026-12-09T10:00:00Z" };
  const ownAsks: Interaction[] = [
    { ...approval, machine_id: "hub", session_id: "main", id: "main-copy", mirror_of: approval.id },
    { ...approval, machine_id: "hub", session_id: "main", id: "more-water" },
    { ...approval, machine_id: "hub", session_id: "main", id: "more-water-copy", mirror_of: "more-water" },
  ];
  const counts = mainDirectionCounts(secretary, {
    waiting: [{ kind: "task", key: "task:garden", todo: garden, status: "needs_you", asks: [approval], countsOpen: true }],
    ownAsks,
    count: 4,
  });
  expect(counts).toEqual({ needs_you: 3, running: true, user_check: 1 });
});

it("uses the older main session's scalar when individual waiting cards are unavailable", () => {
  const waiting = { waiting: [], ownAsks: [], count: 3 };
  expect(mainDirectionCounts(undefined, waiting)).toEqual({ needs_you: 3, running: false });
  expect(mainDirectionCounts(secretary, waiting)).toEqual({ needs_you: 3, running: true, user_check: 1 });
});

it("keeps ordinary chat tasks and plans in their sidebar homes while the main tray still gathers them", () => {
  const garden = { id: "garden", title: "Choose the planters", created_at: "2026-12-09T10:00:00Z", updated_at: "2026-12-09T10:00:00Z" };
  const own = { ...secretary, counts: { ...secretary.counts, needs_you: 0 }, tasks: [] };
  const conversation = { ...secretary, id: "garden-chat", secretary: undefined, tasks: [secretary.tasks![0]] };
  const counts = mainDirectionCounts(own, {
    waiting: [
      { kind: "task", key: "task:garden", todo: garden, status: "needs_you", asks: [approval], countsOpen: true },
      { kind: "plan", key: "plan:seeds", plan: { id: "seeds", conversation: "garden-chat", state: "open", tasks: [] } },
      { kind: "plan", key: "plan:pond", plan: { id: "pond", conversation: "main", state: "open", tasks: [] } },
    ],
    ownAsks: [{ ...approval, machine_id: "hub", session_id: "main", id: "main-copy", mirror_of: approval.id }],
    count: 4,
  }, [conversation]);
  expect(counts.needs_you).toBe(1);
});

it("removes a filed Agent and its mirrored request before applying a scalar secretary count", () => {
  const session = { machine_id: approval.machine_id, session_id: approval.session_id, title: "Planters", status: "blocked", state: "needs_you" as const, cwd: "/" };
  const visible = { ...secretary, id: "garden-chat", secretary: undefined, tasks: [], sessions: [{ ...session, source: "leader" }] };
  const counts = mainDirectionCounts({ ...secretary, tasks: [], counts: { ...secretary.counts, needs_you: 1 } }, {
    waiting: [{ kind: "agent", key: "agent:garden", session, asks: [approval] }],
    ownAsks: [
      { ...approval, machine_id: "hub", session_id: "main", id: "copy", mirror_of: approval.id },
      { ...approval, machine_id: "hub", session_id: "main", id: "secretary" },
    ],
    count: 3,
  }, [visible]);
  expect(counts.needs_you).toBe(1);
});
