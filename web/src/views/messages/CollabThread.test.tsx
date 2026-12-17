// @vitest-environment jsdom
// A collaboration group in the Messages tab (#18605): which member and run each message came from, late replies
// folded, @ relay through the messaging source's send, the owner's pause, and the "New group" seats.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { AgentSession } from "../../lib/agents";
import type { CollabGroupDetail } from "../../lib/collab";
import type { MessagingSourceProvider } from "../../lib/messaging-sources";
import type { Interaction, Session } from "../../lib/types";
import { seatCandidates, seatMember } from "./CollabGroupModal";
import { CollabThread, mentionsIn, turnApproval } from "./CollabThread";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let calls: { method: string; url: string; body?: string }[] = [];

const flush = async (n = 10) => {
  for (let i = 0; i < n; i++) await act(async () => { await Promise.resolve(); });
};

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

export const groupDetail = (): CollabGroupDetail => ({
  group: { id: "grp_1", name: "Release room", topic: "Ship 1.0", visibility: "private", default_policy: { mode: "linear" },
    active_run_id: "run_7", epoch: 2, created_at: "2026-12-06T08:00:00Z", updated_at: "2026-12-06T08:05:00Z" },
  members: [
    { group_id: "grp_1", participant_id: "owner", display_name: "Owner", kind: "human", role: "owner",
      binding: { endpoint_kind: "human_device" }, joined_at: "2026-12-06T08:00:00Z" },
    { group_id: "grp_1", participant_id: "implementer", display_name: "Implementer · Codex", kind: "coding_agent", role: "member",
      binding: { endpoint_kind: "coding_a2a", agent_ref: { machine: "m1", session: "s1" } }, joined_at: "2026-12-06T08:00:01Z" },
    { group_id: "grp_1", participant_id: "reviewer", display_name: "Reviewer · Claude", kind: "persona_agent", role: "reviewer",
      binding: { endpoint_kind: "persona_conversation", conversation_id: "c1" }, joined_at: "2026-12-06T08:00:02Z" },
  ],
  active_run: { id: "run_7", group_id: "grp_1", status: "running", policy: { mode: "linear" }, epoch: 2, current_round: 1,
    causal_hops: 1, active_turn: { run_id: "run_7", epoch: 2, turn_id: "turn_9", speaker_id: "reviewer", round: 1 },
    started_at: "2026-12-06T08:01:00Z", updated_at: "2026-12-06T08:05:00Z" },
  runs: [],
  budget: { group_id: "grp_1", max_group_hops: 40, used_group_hops: 1, max_group_tokens: 200000, used_group_tokens: 420,
    max_run_tokens: 32000, used_run_tokens: 420 },
  messages: [
    { id: "msg_1", group_id: "grp_1", run_id: "run_7", turn_id: "turn_8", round: 1, epoch: 2, position: 1, revision: 1,
      sender_id: "implementer", sender_name: "Implementer · Codex", sender_kind: "coding_agent", kind: "handoff",
      text: "Drafted the store adapter. @reviewer", mentions: ["reviewer"],
      annotations: [{ id: "ann_1", actor_id: "owner", kind: "critique", target_revision: 1, text: "Keep the rollback.", created_at: "2026-12-06T08:04:00Z" }],
      created_at: "2026-12-06T08:03:00Z" },
    { id: "msg_late", group_id: "grp_1", run_id: "run_6", turn_id: "turn_5", epoch: 1, position: 2, revision: 1,
      sender_id: "implementer", sender_name: "Implementer · Codex", sender_kind: "coding_agent", kind: "statement",
      text: "Stale output that arrived after the pause", returned_after_takeover: true, created_at: "2026-12-06T08:04:30Z" },
  ],
});

export function collabProvider(send = vi.fn().mockResolvedValue({ message_id: "msg_sent" })): MessagingSourceProvider {
  return {
    source: { extension: "collab", id: "collab", name: "Collab", capabilities: ["send", "read", "pinned", "mentions", "reactions"] },
    capabilities: {
      canSend: true, canRead: true, isReadOnly: false, hasAccounts: false, hasPinned: true, hasMentions: true, hasAttachments: false,
      hasAttachmentReplies: false, hasThreads: false, hasTopics: false, hasReactions: true, hasReadReceipts: false, hasChatPins: false,
      hasProfiles: false, hasURLPreviews: false,
    },
    status: vi.fn(),
    conversations: vi.fn(),
    messages: vi.fn(),
    send,
    markRead: vi.fn().mockResolvedValue(undefined),
  } as unknown as MessagingSourceProvider;
}

export function stubCollabFetch(detail: CollabGroupDetail) {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method ?? "GET").toUpperCase();
    calls.push({ method, url, body: init?.body ? String(init.body) : undefined });
    if (method === "GET" && url.includes("/collab/groups/grp_1")) return json(detail);
    if (method === "POST" && url.endsWith("/runs/run_7/summary")) return json({ accepted: true }, 202);
    if (method === "POST" && url.includes("/runs/run_7/pause")) return json({ run: { ...detail.active_run, status: "paused" } });
    if (method === "POST") return json({ message: detail.messages[0], run: detail.active_run });
    return json({});
  }));
}

export const collabCalls = () => calls;

beforeEach(() => {
  calls = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("CollabThread", () => {
  it("shows who and which run each message came from, folds late replies, relays @ and pauses", async () => {
    const send = vi.fn().mockResolvedValue({ message_id: "msg_sent" });
    stubCollabFetch(groupDetail());
    await act(async () => { root.render(<CollabThread provider={collabProvider(send)} conversationId="grp_1" />); });
    await flush();

    expect(host.querySelector('[data-testid="collab-active-run"]')?.textContent).toContain("run_7");
    expect(host.querySelector('[data-testid="msg-run-msg_1"]')?.textContent).toContain("run_7");
    expect(host.querySelector('[data-testid="collab-msg-msg_1"]')?.textContent).toContain("Implementer · Codex");
    expect(host.querySelector('[data-testid="collab-budget"]')?.textContent).toContain("1/40");
    expect(host.textContent).toContain("Keep the rollback.");

    // The late reply stays folded until opened.
    expect(host.textContent).not.toContain("Stale output that arrived after the pause");
    const tray = host.querySelector<HTMLButtonElement>('[data-testid="collab-quarantine-tray"] button')!;
    await act(async () => tray.click());
    expect(host.textContent).toContain("Stale output that arrived after the pause");

    // @ chips put the member's id in the composer; the send carries it as a mention.
    const chip = host.querySelector<HTMLButtonElement>('button[title="Reviewer · Claude"]')!;
    expect(chip.textContent).toContain("@reviewer");
    await act(async () => chip.click());
    const textarea = host.querySelector("textarea")!;
    expect(textarea.value).toBe("@reviewer ");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "@reviewer check the rollback");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(send).toHaveBeenCalledWith("grp_1", expect.objectContaining({
      text: "@reviewer check the rollback",
      mentions: [{ user_id: "reviewer", name: "Reviewer · Claude" }],
    }), undefined);

    // Pause goes to the run's own route.
    const pause = [...host.querySelectorAll("button")].find((b) => /Pause|暂停|一時停止/.test(b.textContent ?? ""))!;
    await act(async () => pause.click());
    await flush();
    expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/collab/groups/grp_1/runs/run_7/pause"))).toBe(true);
  });

  it("counts the full roster and marks the current and queued members by id even with identical names", async () => {
    const d = groupDetail();
    for (let i = 3; i <= 32; i++) {
      d.members.push({ ...d.members[1], participant_id: `member${i}`, display_name: "Editor" });
    }
    d.active_run!.pending_queue = ["member32", "implementer"];
    stubCollabFetch(d);
    await act(async () => root.render(<CollabThread provider={collabProvider()} conversationId="grp_1" />));
    const roster = host.querySelector('[data-ui-placement="core/messages.collaboration-mentions"]')!;
    const chips = [...roster.querySelectorAll("button")];
    expect(chips).toHaveLength(32);
    expect(host.textContent).toContain(`${t("messages.collab_seats")} (33)`);
    expect(chips[0].textContent).toContain(t("messages.collab_run_queued"));
    expect(chips[1].textContent).toContain(t("messages.collab_turn_now"));
    expect(chips[2].textContent).not.toContain(t("messages.collab_run_queued"));
    expect(chips[31].textContent).toContain(t("messages.collab_run_queued"));
    await act(async () => chips[31].click());
    expect(host.querySelector("textarea")?.value).toBe("@member32 ");
    expect(calls.some((c) => c.method === "POST")).toBe(false);
  });

  it("matches the private permission card to the live turn and never to another run or session", () => {
    const run = groupDetail().active_run!;
    const permit = { ...run.active_turn!, group_id: run.group_id };
    const ix: Interaction = { id: "approval", kind: "permission", tool_name: "collab_send", private: true,
      machine_id: "", session_id: "", outward_write: true, decision_class: "in_person", tool_input: { permit } };
    expect(turnApproval(run, [ix])).toBe(ix);
    expect(turnApproval({ ...run, status: "paused" }, [ix])).toBeUndefined();
    expect(turnApproval(run, [{ ...ix, outward_write: false }, { ...ix, decision_class: undefined }])).toBeUndefined();
    expect(turnApproval(run, [{ ...ix, private: false }, { ...ix, session_id: "c1" }, { ...ix, delegating: true }])).toBeUndefined();
    for (const change of [{ group_id: "other" }, { run_id: "old" }, { epoch: 1 }, { speaker_id: "owner" }, { turn_id: "turn_8" }]) {
      expect(turnApproval(run, [{ ...ix, tool_input: { permit: { ...permit, ...change } } }])).toBeUndefined();
    }
  });

  it("keeps the draft and the original message id if the receipt is lost", async () => {
    const send = vi.fn().mockRejectedValueOnce(new Error("Disconnected")).mockResolvedValue({ message_id: "sent" });
    stubCollabFetch(groupDetail());
    await act(async () => root.render(<CollabThread provider={collabProvider(send)} conversationId="grp_1" />));
    const chip = host.querySelector<HTMLButtonElement>('button[title="Reviewer · Claude"]')!;
    await act(async () => chip.click());
    const field = host.querySelector("textarea")!;
    const submit = () => act(async () => {
      field.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await submit();
    expect(field.value).toBe("@reviewer ");
    await submit();
    expect(send).toHaveBeenCalledTimes(2);
    expect(send.mock.calls[1][1]).toEqual(send.mock.calls[0][1]);
    expect(field.value).toBe("");
  });

  it("shows a stopped turn after restart and starts only after topic confirmation", async () => {
    const d = groupDetail();
    d.members[1].role = "chair";
    d.runs.push({ ...d.active_run!, status: "stopped", stop_reason: "dispatch_interrupted", active_turn: undefined });
    d.active_run = undefined;
    d.group.active_run_id = undefined;
    stubCollabFetch(d);
    await act(async () => root.render(<CollabThread provider={collabProvider()} conversationId="grp_1" />));
    expect(host.querySelector('[data-testid="collab-last-run"]')?.textContent).toContain(t("messages.collab_dispatch_interrupted"));
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent === t("messages.collab_roundtable"))!;
    await act(async () => button.click());
    const form = host.querySelector("form")!;
    expect(form.querySelector("input")?.value).toBe("Ship 1.0");
    expect(calls.some((c) => c.method === "POST")).toBe(false);
    await act(async () => form.requestSubmit());
    const sent = calls.filter((c) => c.method === "POST" && c.url.endsWith("/collab/groups/grp_1/roundtable"));
    expect(sent.map((c) => JSON.parse(c.body!))).toEqual([{ topic: "Ship 1.0" }]);
  });

  it("requests a chair summary in the feedback window and waits for its own approved turn", async () => {
    const d = groupDetail();
    const run = d.active_run!;
    run.policy = { mode: "roundtable", chair_id: "implementer" };
    run.roundtable_phase = "feedback_window";
    run.active_turn = undefined;
    d.members[1].role = "chair";
    stubCollabFetch(d);
    const provider = collabProvider();
    await act(async () => root.render(<CollabThread provider={provider} conversationId="grp_1" />));
    const summary = () => [...host.querySelectorAll("button")].find((b) => b.textContent === t("messages.collab_summary"));
    expect(calls.some((c) => c.method === "POST")).toBe(false);
    // The next detail read reports a live chair turn. Its permission card follows the same path as other turns.
    run.active_turn = { run_id: run.id, epoch: run.epoch, turn_id: "turn_10", speaker_id: "implementer", round: 1 };
    await act(async () => summary()!.click());
    const posted = calls.filter((c) => c.method === "POST");
    expect(posted).toHaveLength(1);
    expect(posted[0].url).toContain("/collab/groups/grp_1/runs/run_7/summary");
    expect(JSON.parse(posted[0].body!)).toEqual({});
    expect(summary()).toBeUndefined();
    expect(host.querySelector('[data-testid="collab-active-run"]')?.textContent).toContain("Implementer · Codex");
    expect(provider.send).not.toHaveBeenCalled();
  });

  it("shows no controls to a read-only viewer", async () => {
    const provider = collabProvider();
    stubCollabFetch(groupDetail());
    await act(async () => root.render(<CollabThread provider={{ ...provider, capabilities: {
      ...provider.capabilities, canSend: false, isReadOnly: true,
    } }} conversationId="grp_1" />));
    expect(host.textContent).toContain(t("messages.read_only_badge"));
    expect(provider.markRead).not.toHaveBeenCalled();
    expect(host.querySelector("textarea, form, [data-testid='collab-msg-msg_1'] button")).toBeNull();
    expect(calls.some((c) => c.method === "POST")).toBe(false);
  });

  it("shows the live topic instead of start instructions while waiting on the first answer", async () => {
    const d = groupDetail();
    d.messages = [];
    d.active_run!.topic = "Review scope";
    stubCollabFetch(d);
    await act(async () => root.render(<CollabThread provider={collabProvider()} conversationId="grp_1" />));
    expect(host.textContent).toContain("Review scope");
    expect(host.textContent).not.toContain(t("messages.collab_empty"));
  });

  it("cannot start a roundtable with only a chair and a relay-only speaker", async () => {
    const d = groupDetail();
    d.active_run = undefined;
    d.group.active_run_id = undefined;
    d.members[1].role = "chair";
    d.members[2] = { ...d.members[2], kind: "personal_agent", binding: { endpoint_kind: "ensemble_relay", conversation_id: "assistant:x" } };
    d.messages.push({ ...d.messages[0], id: "draft", kind: "relay_draft", sender_id: "reviewer", epoch: 1 });
    stubCollabFetch(d);
    await act(async () => root.render(<CollabThread provider={collabProvider()} conversationId="grp_1" />));
    const start = [...host.querySelectorAll("button")].find((b) => b.textContent === t("messages.collab_roundtable"))!;
    expect(start.disabled).toBe(true);
    expect(host.querySelector('[data-testid="collab-msg-draft"] button')).toBeNull();
    expect(calls.some((c) => c.method === "POST")).toBe(false);
  });

  it.each([
    ["Verifier", "Verifier"],
    ["  ", t("messages.kind_agent")],
    ["Implementer · club:agents/review", t("messages.kind_agent")],
  ])("labels the relay without exposing its address and sends only the approved summary (%s)", async (displayName, label) => {
    const d = groupDetail();
    const target = "club:agents/review";
    d.active_run!.active_turn!.speaker_id = "verifier";
    d.members.push({ ...d.members[2], participant_id: "verifier", kind: "personal_agent", display_name: displayName,
      binding: { endpoint_kind: "ensemble_relay", conversation_id: target } });
    d.messages.push({ ...d.messages[0], id: "draft", kind: "relay_draft", sender_id: "verifier", sender_kind: "personal_agent",
      sender_name: displayName, text: "Do not forward automatically" });
    stubCollabFetch(d);
    await act(async () => root.render(<CollabThread provider={collabProvider()} conversationId="grp_1" />));
    const row = host.querySelector('[data-testid="collab-msg-draft"]')!;
    expect(row.querySelector("a")).toBeNull();
    await act(async () => row.querySelector("button")!.click());
    expect(row.querySelector("form p")?.textContent).toBe(t("messages.collab_relay_target", { target: label }));
    expect(host.textContent).not.toContain(target);
    const field = row.querySelector("textarea")!;
    expect(field.placeholder).toBe(t("messages.collab_forward_placeholder", { name: label }));
    expect(field.getAttribute("aria-label")).toBe(field.placeholder);
    expect(field.value).toBe("");
    expect(calls.some((c) => c.method === "POST")).toBe(false);
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(field, "Approved summary");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => row.querySelector("form")!.requestSubmit());
    const sent = calls.filter((c) => c.method === "POST" && c.url.endsWith("/messages/draft/relay"));
    expect(sent.map((c) => JSON.parse(c.body!))).toEqual([{ text: "Approved summary" }]);
    expect(row.querySelector("form, textarea")).toBeNull();
    expect(row.textContent).toContain(t("messages.collab_relay_prompt", { name: label }));
    expect(host.textContent).not.toContain(target);
    const stay = row.querySelector("button")!;
    expect(stay.textContent).toBe(t("messages.collab_stay"));
    const currentURL = location.href;
    await act(async () => stay.click());
    expect(row.querySelector("a")).toBeNull();
    expect(location.href).toBe(currentURL);
    expect(row.textContent).toContain(t("messages.collab_relay_sent"));
    await act(async () => row.querySelector("button")!.click());
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
    const link = row.querySelector("a")!;
    expect(link.textContent).toBe(t("messages.collab_open_relay"));
    expect(link.getAttribute("href")).toBe("/messages/agent/club%3Aagents%2Freview");
    expect(calls.some((c) => c.url.includes("/agents/"))).toBe(false);
  });

  it("only mentions members that answer, once each", () => {
    const d = groupDetail();
    expect(mentionsIn("@owner @reviewer and @reviewer, @nobody, me@reviewer", d.members))
      .toEqual([{ user_id: "reviewer", name: "Reviewer · Claude" }]);
  });
});

describe("CollabGroupModal seats", () => {
  const s = (machine: string, session: string, title: string) => ({ machine_id: machine, session_id: session, title }) as Session;

  it("offers Persona chats first, then coding Agents, each once", () => {
    const list = seatCandidates([s("hub", "c1", "Plans")], { mac: [s("mac", "x1", "Codex"), s("hub", "c1", "Plans")] });
    expect(list.map((c) => [c.kind, c.session])).toEqual([["persona", "c1"], ["coding", "x1"]]);
  });

  it("offers eligible coding summaries and writable Ensemble conversations without asserting permissions", () => {
    const agent = { id: "club:agents/check", provider: "muse", title: "Check", canSend: true } as AgentSession;
    const list = seatCandidates([], { m1: [{ ...s("m1", "gone", "Old"), archived: true }] },
      [agent, agent, { ...agent, id: "read-only", canSend: false }], [s("m1", "x2", "Worker")]);
    expect(list.map((c) => c.key)).toEqual(["coding:m1/x2", "ensemble:club:agents/check"]);
    expect(seatMember({ id: "verifier", role: "reviewer" }, list[1]).binding).toEqual({
      endpoint_kind: "ensemble_relay", conversation_id: agent.id,
    });
  });

  it("binds a coding seat over A2A by machine and session, a Persona seat by conversation", () => {
    const [persona, coding] = seatCandidates([s("hub", "c1", "Plans")], { mac: [s("mac", "x1", "Codex")] });
    expect(seatMember({ id: "implementer", role: "member" }, coding).binding).toEqual({ endpoint_kind: "coding_a2a", agent_ref: { machine: "mac", session: "x1" } });
    expect(seatMember({ id: "architect", role: "chair" }, persona)).toMatchObject({ participant_id: "architect", role: "chair", kind: "persona_agent",
      binding: { endpoint_kind: "persona_conversation", conversation_id: "c1" } });
  });
});

describe("CollabThread annotations", () => {
  it("annotates an Agent's answer on its revision and sends it back to its author in one step", async () => {
    const detail = groupDetail();
    detail.active_run = undefined;
    detail.group.active_run_id = undefined;
    stubCollabFetch(detail);
    await act(async () => { root.render(<CollabThread provider={collabProvider()} conversationId="grp_1" />); });
    await flush();

    const row = host.querySelector('[data-testid="collab-msg-msg_1"]')!;
    const annotate = [...row.querySelectorAll("button")].find((b) => /Annotate|批注|注記/.test(b.textContent ?? ""))!;
    await act(async () => annotate.click());
    const form = host.querySelector<HTMLFormElement>('[data-testid="collab-annotate-msg_1"]')!;
    const input = form.querySelector("input")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Keep the old shortcut.");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { form.requestSubmit(); });
    await flush();
    const posted = collabCalls().find((c) => c.method === "POST" && c.url.endsWith("/collab/groups/grp_1/messages/msg_1/annotations"));
    expect(posted && JSON.parse(posted.body ?? "{}")).toEqual({ kind: "critique", text: "Keep the old shortcut.", target_revision: 1 });

    const back = [...host.querySelector('[data-testid="collab-msg-msg_1"]')!.querySelectorAll("button")]
      .find((b) => /Send back to author|退回原作者修改|作成者に差し戻す/.test(b.textContent ?? ""))!;
    await act(async () => back.click());
    await flush();
    expect(collabCalls().some((c) => c.method === "POST" && c.url.endsWith("/collab/groups/grp_1/messages/msg_1/request-revision"))).toBe(true);
  });

  it("offers no send-back while a run is in flight, and none on the owner's or a late message", async () => {
    stubCollabFetch(groupDetail());
    await act(async () => { root.render(<CollabThread provider={collabProvider()} conversationId="grp_1" />); });
    await flush();
    const backs = [...host.querySelectorAll("button")].filter((b) => /Send back to author|退回原作者修改|作成者に差し戻す/.test(b.textContent ?? ""));
    expect(backs).toHaveLength(0);
    const tray = host.querySelector<HTMLButtonElement>('[data-testid="collab-quarantine-tray"] button')!;
    await act(async () => tray.click());
    const late = host.querySelector('[data-testid="collab-msg-msg_late"]')!;
    expect([...late.querySelectorAll("button")].some((b) => /Annotate|批注|注記/.test(b.textContent ?? ""))).toBe(false);
  });
});
