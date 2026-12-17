// A collaboration group (#18605) opened in the Messages tab: the group's own log, which member and which run each
// message came from, @ relay to the group's Agents, a roundtable, and the owner's pause / take over / end. Late replies
// that arrived after the owner took over stay folded. Opened in place of the generic MessagingThread for the "collab"
// source (Messages.tsx); sending still goes through the messaging source's own send.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { requestRoute } from "../../lib/card-focus";
import {
  annotateCollabMessage,
  collabGroup,
  mentionableMembers,
  pauseCollabRun,
  relayCollabDraft,
  requestCollabRevision,
  requestCollabSummary,
  splitLateReplies,
  startCollabRoundtable,
  stopCollabRun,
  takeOverCollabGroup,
  type CollabAnnotation,
  type CollabGroupDetail,
  type CollabMember,
  type CollabMessage,
  type CollabRun,
} from "../../lib/collab";
import type { MessagingMention, MessagingOutgoing } from "../../lib/extension-wire";
import { clock } from "../../lib/format";
import type { MessagingSourceProvider } from "../../lib/messaging-sources";
import { isResumed } from "../../lib/reconnect";
import type { Route } from "../../lib/router";
import { onHubEvent, useStore } from "../../lib/store";
import { userCards } from "../../lib/supervisor-held";
import type { Interaction } from "../../lib/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button, cx, IconButton, Loading, Menu, Pill, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { NARROW, useMedia } from "../../ui/media-query";
import { CollabRouteConfirm } from "./CollabRouteConfirm";
import {
  MESSAGES_COLLABORATION_MENTIONS,
  MESSAGES_COLLABORATION_QUARANTINE,
  projectMessagesWorkspaceToolbar,
} from "./messages-workspace-placements";

function newClientId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return crypto.randomUUID().toLowerCase();
  return `c-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

/** The @ids in text that name a member the owner can hand work to, in order, each once. */
export function mentionsIn(text: string, members: readonly CollabMember[]): MessagingMention[] {
  const names = new Map(mentionableMembers(members).map((m) => [m.participant_id, m.display_name]));
  const out: MessagingMention[] = [];
  for (const match of text.matchAll(/(^|[^\w@])@([\w-]+)/g)) {
    const id = match[2];
    const name = names.get(id);
    if (name !== undefined && !out.some((m) => m.user_id === id)) out.push({ user_id: id, name });
  }
  return out;
}

// Keep private Ensemble addresses in bindings, even when a label includes the address.
function memberLabel(member: CollabMember | undefined, fallback = "") {
  if (member?.binding?.endpoint_kind !== "ensemble_relay") return member?.display_name ?? fallback;
  const name = member.display_name?.trim();
  const id = member.binding.conversation_id;
  if (!name || (id && name.includes(id))) return t("messages.kind_agent");
  return name;
}

const RUN_STATUS: Record<string, () => string> = {
  queued: () => t("messages.collab_run_queued"),
  running: () => t("messages.collab_run_running"),
  paused: () => t("messages.collab_run_paused"),
  waiting_decision: () => t("messages.collab_run_waiting_decision"),
  converged: () => t("messages.collab_run_converged"),
  stopped: () => t("messages.collab_run_stopped"),
  aborted: () => t("messages.collab_run_stopped"),
};

function dispatchFailure(reason?: string) {
  switch (reason) {
    case "dispatch_denied": return t("messages.collab_dispatch_denied");
    case "dispatch_failed": return t("messages.collab_dispatch_failed");
    case "dispatch_interrupted": return t("messages.collab_dispatch_interrupted");
  }
}

/** Link to the owner's existing card. The group itself never answers a permission request. */
export function turnApproval(run: CollabRun | undefined, interactions: readonly Interaction[]) {
  const turn = run?.active_turn;
  if (!turn || run?.status !== "running") return;
  return userCards(interactions).find((ix) => {
    if (ix.kind !== "permission" || ix.tool_name !== "collab_send" || !ix.private || ix.mirror_of ||
        !ix.outward_write || ix.decision_class !== "in_person" || ix.machine_id !== "" || ix.session_id !== "") return false;
    const permit = ix.tool_input?.permit as Record<string, unknown> | undefined;
    return !!permit && permit.group_id === run.group_id && permit.run_id === run.id && permit.turn_id === turn.turn_id
      && permit.epoch === turn.epoch && permit.speaker_id === turn.speaker_id;
  });
}

const ROLE: Record<string, () => string> = {
  chair: () => t("messages.collab_role_chair"),
  member: () => t("messages.collab_role_member"),
  reviewer: () => t("messages.collab_role_reviewer"),
  observer: () => t("messages.collab_role_observer"),
};

const NOTE: Record<string, () => string> = {
  comment: () => t("messages.collab_note_comment"),
  critique: () => t("messages.collab_note_critique"),
  evidence: () => t("messages.collab_note_evidence"),
  objection: () => t("messages.collab_note_objection"),
};

export interface CollabThreadProps {
  provider: MessagingSourceProvider;
  conversationId: string;
  account?: string;
}

export function CollabThread({ provider, conversationId, account }: CollabThreadProps) {
  const [detail, setDetail] = useState<CollabGroupDetail | null>(null);
  const [error, setError] = useState("");
  const [draft, setDraft] = useState("");
  const readOnly = useStore((s) => s.readOnlySession) || !provider.send || !provider.capabilities.canSend;
  const pendingSend = useRef<MessagingOutgoing | null>(null);
  const [sending, setSending] = useState(false);
  const [busy, setBusy] = useState("");
  const [lateOpen, setLateOpen] = useState(false);
  const [roundtableDraft, setRoundtable] = useState<string | null>(null);
  const mentionMenu = useMenu();
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const toolbarPlacement = useMemo(
    () => projectMessagesWorkspaceToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const mentionsVis = readOnly ? "hidden" : toolbarPlacement.visibility[MESSAGES_COLLABORATION_MENTIONS];
  const quarantineVis = toolbarPlacement.visibility[MESSAGES_COLLABORATION_QUARANTINE];
  const endRef = useRef<HTMLDivElement>(null);
  const lastRead = useRef(0);
  const generation = useRef(0);

  const load = useCallback(async () => {
    const request = ++generation.current;
    try {
      const d = await collabGroup(conversationId);
      if (request !== generation.current) return;
      setDetail(d);
      setError("");
      const last = d.messages?.at(-1);
      if (!readOnly && last && last.position > lastRead.current && provider.markRead) {
        lastRead.current = last.position;
        void provider.markRead(conversationId, { position: String(last.position) }, account).catch(() => {});
      }
    } catch (e) {
      if (request === generation.current) setError(errorText(e));
    }
  }, [conversationId, provider, account, readOnly]);

  useEffect(() => {
    setDetail(null);
    lastRead.current = 0;
    void load();
    return () => { generation.current++; };
  }, [load]);

  useEffect(() => onHubEvent("hello", (ev) => {
    if (!isResumed(ev)) void load();
  }), [load]);

  useEffect(() => onHubEvent("messaging", (ev) => {
    if (ev.source !== provider.source.id) return;
    const convs = Array.isArray(ev.conversations) ? ev.conversations : [];
    if (convs.length === 0 || convs.includes(conversationId)) void load();
  }), [provider.source.id, conversationId, load]);

  const members = useMemo(() => detail?.members ?? [], [detail]);
  const byId = useMemo(() => new Map(members.map((m) => [m.participant_id, m])), [members]);
  const { shown, late } = useMemo(() => splitLateReplies(detail?.messages ?? []), [detail]);
  const mentionable = useMemo(() => mentionableMembers(members), [members]);
  const run = detail?.active_run;
  const lastRun = run ?? detail?.runs?.at(-1);
  const failure = dispatchFailure(lastRun?.stop_reason);
  const approval = useStore((s) => readOnly ? undefined : turnApproval(run, s.interactions));

  useEffect(() => {
    endRef.current?.scrollIntoView?.({ block: "end" });
  }, [shown.length]);

  const send = async () => {
    const text = draft.trim();
    if (!text || sending || readOnly || !provider.send) return;
    // If the receipt was lost, retry the same request with its original id and mentions.
    const outgoing = pendingSend.current?.text === text ? pendingSend.current
      : { client_id: newClientId(), text, mentions: mentionsIn(text, members) };
    pendingSend.current = outgoing;
    setSending(true);
    try {
      await provider.send(conversationId, outgoing, account);
      pendingSend.current = null;
      setDraft((current) => current === draft ? "" : current);
      await load();
    } catch (e) {
      toast(errorText(e));
    } finally {
      setSending(false);
    }
  };

  const control = async (name: string, fn: () => Promise<unknown>) => {
    if (readOnly || busy) return;
    setBusy(name);
    try {
      await fn();
      if (name === "roundtable") setRoundtable(null);
      await load();
    } catch (e) {
      toast(errorText(e));
    } finally {
      setBusy("");
    }
  };

  const mention = (id: string) => setDraft((d) => (mentionsIn(d, members).some((m) => m.user_id === id)
    ? d : `${d.trim() ? `${d.trimEnd()} ` : ""}@${id} `));

  if (!detail) {
    return error
      ? <div className="p-5 text-tree-row text-red">{error}</div>
      : <div className="p-5"><Loading label={t("messages.collab_loading")} /></div>;
  }

  const chair = detail.group.default_policy?.chair_id || mentionable.find((m) => m.role === "chair")?.participant_id;
  const canRoundtable = chair && mentionable.some((m) => m.participant_id !== chair && m.binding.endpoint_kind !== "ensemble_relay");
  const roundtable = !readOnly && canRoundtable ? roundtableDraft : null;
  // Sending the summary request schedules a separate approval for the chair. It never approves that turn.
  const summaryRequest = run?.status === "running" && run.policy?.mode === "roundtable"
    && run.roundtable_phase === "feedback_window" && !run.active_turn ? {
      confirm: () => void control("summary", () => requestCollabSummary(conversationId, run.id)),
    } : undefined;
  const turnLabel = (id: string) => {
    if (!run || (run.status !== "running" && run.status !== "queued")) return;
    if (id === run.active_turn?.speaker_id) {
      return approval ? t("messages.collab_run_waiting_decision") : t("messages.collab_turn_now");
    }
    if (run.pending_queue?.includes(id)) return t("messages.collab_run_queued");
  };
  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex shrink-0 flex-wrap items-center gap-2 border-b border-line px-4 py-2 sm:px-6">
        <span className="inline-flex items-center gap-1 text-submeta font-medium text-ink">
          {t("messages.collab_seats")} ({members.length})
        </span>
        {lastRun ? (
          <span role="status" data-testid={run ? "collab-active-run" : "collab-last-run"}
            className="flex min-w-0 flex-wrap items-center gap-1.5 text-submeta text-ink-2">
            <Pill tone={failure ? "orange" : run?.status === "running" ? "green" : undefined}>
              {lastRun.stop_reason === "completed" ? t("messages.collab_run_converged") :
                (RUN_STATUS[lastRun.status]?.() ?? t("messages.collab_run_unknown"))}
            </Pill>
            <span className="truncate">{t("messages.collab_run_label", { run: lastRun.id, round: lastRun.current_round })}</span>
            {failure && <span className="text-red">{failure}</span>}
            {run?.active_turn && (
              <span className="truncate font-medium text-ink">
                {t("messages.collab_turn_holder", { name: memberLabel(byId.get(run.active_turn.speaker_id), run.active_turn.speaker_id) })}
              </span>
            )}
            {approval && (
              <CollabRouteConfirm key={approval.id} to={requestRoute(approval)}
                prompt={t("messages.collab_review_prompt")} label={t("messages.collab_review_send")} />
            )}
          </span>
        ) : (
          <span className="text-submeta text-ink-3">{t("messages.collab_no_run")}</span>
        )}
        {detail.budget && (
          <span data-testid="collab-budget" className="text-submeta text-ink-3">
            {t("messages.collab_budget", {
              hops: detail.budget.used_group_hops,
              maxHops: detail.budget.max_group_hops,
              tokens: detail.budget.used_group_tokens,
              maxTokens: detail.budget.max_group_tokens,
            })}
          </span>
        )}
        {error && <p role="alert" className="text-submeta text-red">{error}</p>}
        {!readOnly && <div className="ml-auto flex flex-wrap items-center gap-1.5">
          {summaryRequest && (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-submeta text-ink-2">{t("messages.collab_summary_prompt")}</span>
              <Button tone="primary" busy={busy === "summary"} disabled={!!busy} onClick={summaryRequest.confirm}>
                {t("messages.collab_summary")}
              </Button>
            </div>
          )}
          {run?.status === "running" && (
            /* pauses the active collaboration run */
            <Button tone="secondary" icon="pause" busy={busy === "pause"} onClick={() => void control("pause", () => pauseCollabRun(conversationId, run.id))}>
              {t("messages.collab_pause")}
            </Button>
          )}
          {run && (
            /* stops the active collaboration run */
            <Button tone="secondary" icon="stop" busy={busy === "stop"} onClick={() => void control("stop", () => stopCollabRun(conversationId, run.id))}>
              {t("messages.collab_end")}
            </Button>
          )}
          {/* host-protected owner takeover control for collaboration group */}
          <Button tone="secondary" icon="hand" busy={busy === "takeover"} onClick={() => void control("takeover", () => takeOverCollabGroup(conversationId))}>
            {t("messages.collab_take_over")}
          </Button>
          {!run && (
            /* toggles the local roundtable topic input */
            <Button tone="secondary" icon="users" expanded={roundtable !== null} disabled={!!busy || !canRoundtable}
              title={canRoundtable ? undefined : t("messages.collab_need_chair")}
              onClick={() => setRoundtable((v) => (v === null ? detail.group.topic ?? "" : null))}>
              {t("messages.collab_roundtable")}
            </Button>
          )}
        </div>}
        {roundtable !== null && !run && (
          <form
            className="flex w-full items-center gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              const topic = roundtable.trim();
              if (!topic) return;
              void control("roundtable", () => startCollabRoundtable(conversationId, { topic }));
            }}
          >
            <input
              value={roundtable}
              disabled={!!busy}
              onChange={(e) => setRoundtable(e.target.value)}
              placeholder={t("messages.collab_roundtable_topic")}
              aria-label={t("messages.collab_roundtable_topic")}
              className="min-w-0 flex-1 rounded-control bg-field px-3 py-1.5 text-tree-row text-ink outline-none placeholder:text-ink-3"
            />
            <Button tone="primary" type="submit" busy={busy === "roundtable"} disabled={!roundtable.trim()}>
              {t("messages.collab_roundtable_start")}
            </Button>
          </form>
        )}
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4 sm:px-6">
        <div className="mx-auto flex max-w-[760px] flex-col gap-3">
          {shown.length === 0 && (
            <div className="break-words py-12 text-center text-tree-row text-ink-3">
              {lastRun || readOnly ? lastRun?.topic || detail.group.topic : t("messages.collab_empty")}
            </div>
          )}
          {shown.map((m) => (
            <CollabRow key={m.id} message={m} member={byId.get(m.sender_id)} members={byId} groupId={conversationId} onChanged={load}
              canWrite={!readOnly} canRelay={m.epoch === detail.group.epoch}
              canRevise={!run || (run.status !== "running" && run.status !== "queued")} />
          ))}
          {late.length > 0 && quarantineVis !== "hidden" && (
            <div data-testid="collab-quarantine-tray" data-ui-placement={MESSAGES_COLLABORATION_QUARANTINE} className="rounded-card bg-inset px-3 py-2">
              {/* projected collaboration-quarantine late-replies tray toggle */}
              <button
                type="button"
                className="flex w-full items-center gap-1.5 text-left text-submeta text-ink-3"
                aria-expanded={lateOpen}
                onClick={() => setLateOpen((v) => !v)}
              >
                <Icon name={lateOpen ? "chevron" : "chevronRight"} size={12} />
                <span className="truncate">{t("messages.collab_late_replies", { count: late.length })}</span>
              </button>
              {lateOpen && (
                <div className="mt-2 flex flex-col gap-2">
                  {late.map((m) => <CollabRow key={m.id} message={m} member={byId.get(m.sender_id)} members={byId} groupId={conversationId} onChanged={load} />)}
                </div>
              )}
            </div>
          )}
          <div ref={endRef} />
        </div>
      </div>

      <div className="shrink-0 border-t border-line bg-surface px-4 py-3 sm:px-6">
        <div className="mx-auto max-w-[760px]">
          {mentionable.length > 0 && mentionsVis === "pinned" && (
            <div className="mb-1.5 flex max-h-24 flex-wrap items-center gap-1.5 overflow-y-auto sm:max-h-32"
              role="group" aria-label={t("messages.collab_mention_hint")} data-ui-placement={MESSAGES_COLLABORATION_MENTIONS}>
              {mentionable.map((m) => {
                const name = memberLabel(m);
                const label = turnLabel(m.participant_id);
                const current = label && run?.active_turn?.speaker_id === m.participant_id;
                return (
                  /* projected collaboration-mentions quick-mention chip */
                  <button
                    key={m.participant_id}
                    type="button"
                    title={name}
                    onClick={() => mention(m.participant_id)}
                    className={cx("inline-flex min-w-0 max-w-full items-center gap-1.5 rounded-full px-2 py-1 text-submeta hover:bg-accent-tint",
                      current ? "bg-accent-tint" : "bg-field")}
                  >
                    <span className="truncate font-medium text-ink">{name}</span>
                    <span className="max-w-32 truncate text-ink-2">@{m.participant_id}</span>
                    {label && <Pill size="sm" className="shrink-0" tone={current ? "accent" : undefined}>{label}</Pill>}
                  </button>
                );
              })}
            </div>
          )}
          {mentionable.length > 0 && mentionsVis === "more" && (
            <div className="mb-1.5 flex items-center" data-ui-placement={MESSAGES_COLLABORATION_MENTIONS}>
              {/* overflow menu trigger for projected collaboration-mentions action */}
              <IconButton icon="at" label={t("messages.collab_mention_hint")} active={Boolean(mentionMenu.anchor)} onClick={mentionMenu.open} />
              {mentionMenu.anchor && (
                /* overflow menu for projected collaboration-mentions choices */
                <Menu
                  anchor={mentionMenu.anchor}
                  onClose={mentionMenu.close}
                  align="left"
                  items={mentionable.map((m) => ({
                    key: m.participant_id,
                    label: memberLabel(m),
                    detail: [`@${m.participant_id}`, turnLabel(m.participant_id)].filter(Boolean).join(" · "),
                    onSelect: () => mention(m.participant_id),
                  }))}
                />
              )}
            </div>
          )}
          {readOnly ? <p className="text-submeta text-ink-2">{t("messages.read_only_badge")}</p> : (
            <>
              <div className="flex items-end gap-2">
                <textarea
                  value={draft}
                  onChange={(e) => setDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" && !e.shiftKey && !e.altKey && !e.nativeEvent.isComposing) {
                      e.preventDefault();
                      void send();
                    }
                  }}
                  rows={1}
                  placeholder={t("messages.collab_composer")}
                  aria-label={t("messages.collab_composer")}
                  className="min-w-0 max-h-32 min-h-[38px] flex-1 resize-none rounded-control bg-field px-3 py-2 text-tree-row text-ink outline-none placeholder:text-ink-3"
                />
                {/* host-protected send control in collaboration thread composer */}
                <Button tone="primary" icon="send" busy={sending} disabled={!draft.trim() || !provider.send} onClick={() => void send()}>
                  {t("messages.send")}
                </Button>
              </div>
              <p className="mt-1 text-submeta text-ink-3">{t("messages.collab_mention_hint")}</p>
            </>
          )}
        </div>
      </div>
    </div>
  );
}

const NOTE_KINDS: CollabAnnotation["kind"][] = ["comment", "critique", "evidence", "objection"];

function CollabRow({ message: m, member, members, groupId, onChanged, canWrite, canRelay, canRevise = false }: {
  message: CollabMessage;
  member?: CollabMember;
  members: Map<string, CollabMember>;
  groupId: string;
  onChanged: () => Promise<void>;
  canWrite?: boolean;
  canRelay?: boolean;
  /** No run is in flight: an Agent's answer can be sent back to its author. */
  canRevise?: boolean;
}) {
  const [relay, setRelay] = useState<string | null>(null);
  const [relaying, setRelaying] = useState(false);
  const cancel = () => { if (!relaying) setRelay(null); };
  const [relayedTo, setRelayedTo] = useState<string>();
  const relayName = member ? memberLabel(member) : t("messages.kind_agent");
  const target = canWrite && canRelay && member?.binding?.endpoint_kind === "ensemble_relay"
    ? member.binding.conversation_id : undefined;
  // Navigate only on request. A send receipt does not identify a reply in the private conversation.
  const agentChat: Route | undefined = target && relayedTo === target ? { name: "messages", path: ["agent", target] } : undefined;
  const [note, setNote] = useState<{ kind: CollabAnnotation["kind"]; text: string } | null>(null);
  const [working, setWorking] = useState("");
  const byAgent = canWrite && Boolean(member && member.kind !== "human" && member.role !== "observer") && m.kind !== "relay_draft" && !m.returned_after_takeover;
  const act = (name: string, fn: () => Promise<unknown>, after?: () => void) => {
    setWorking(name);
    fn()
      .then(() => { after?.(); return onChanged(); })
      .catch((err) => toast(errorText(err)))
      .finally(() => setWorking(""));
  };
  if (m.kind === "system") {
    return <div className="py-1 text-center text-submeta text-ink-3">{m.text}</div>;
  }
  const annotations = (m.annotations ?? []).filter((a) => a.target_revision === m.revision);
  return (
    <div data-testid={`collab-msg-${m.id}`} className={cx("flex flex-col gap-1", m.sender_kind === "human" && "items-end")}>
      <div className="flex flex-wrap items-center gap-1.5 text-submeta text-ink-3">
        <span className="font-medium text-ink-2">{m.kind === "relay_draft" ? relayName : m.sender_name || member?.display_name || m.sender_id}</span>
        {member && ROLE[member.role] && <Pill size="sm">{ROLE[member.role]()}</Pill>}
        {m.kind === "handoff" && <Pill size="sm" tone="accent">{t("messages.collab_handoff")}</Pill>}
        {m.run_id && (
          <span data-testid={`msg-run-${m.id}`}>{t("messages.collab_msg_run", { run: m.run_id, round: m.round ?? 1 })}</span>
        )}
        {m.revision > 1 && <span>{t("messages.collab_revision", { revision: m.revision })}</span>}
        <span>{clock(m.created_at)}</span>
      </div>
      <div
        className={cx(
          "max-w-full whitespace-pre-wrap break-words rounded-card px-3 py-2 text-tree-row",
          m.sender_kind === "human" ? "bg-accent-tint text-ink" : m.kind === "relay_draft" ? "bg-inset text-ink-2" : "bg-field text-ink",
        )}
      >
        {m.kind === "relay_draft" ? t("messages.collab_relay_draft") : m.text}
      </div>
      {annotations.length > 0 && (
        <ul className="flex flex-col gap-0.5 pl-3">
          {annotations.map((a) => (
            <li key={a.id} className="text-submeta text-ink-3">
              <span className="font-medium text-ink-2">{(NOTE[a.kind] ?? NOTE.comment)()}</span>
              {" · "}{memberLabel(members.get(a.actor_id), a.actor_id)}{": "}{a.text}
            </li>
          ))}
        </ul>
      )}
      {byAgent && note === null && (
        <div className="flex flex-wrap items-center gap-1.5">
          {/* opens local annotation form on an agent collaboration message */}
          <Button tone="secondary" icon="pencil" onClick={() => setNote({ kind: "critique", text: "" })}>{t("messages.collab_annotate")}</Button>
          {canRevise && (
            /* requests a revision on an agent collaboration message */
            <Button
              tone="secondary"
              icon="cornerUpLeft"
              busy={working === "revise"}
              onClick={() => act("revise", () => requestCollabRevision(groupId, m.id))}
            >
              {t("messages.collab_send_back")}
            </Button>
          )}
        </div>
      )}
      {byAgent && note !== null && (
        <form
          data-testid={`collab-annotate-${m.id}`}
          className="flex w-full flex-wrap items-end gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (!note.text.trim()) return;
            act("note", () => annotateCollabMessage(groupId, m.id, { kind: note.kind, text: note.text.trim(), target_revision: m.revision }), () => setNote(null));
          }}
        >
          <select
            value={note.kind}
            onChange={(e) => setNote({ ...note, kind: e.target.value as CollabAnnotation["kind"] })}
            aria-label={t("messages.collab_annotate")}
            className="rounded-control bg-field px-2 py-1.5 text-tree-row text-ink outline-none"
          >
            {NOTE_KINDS.map((k) => <option key={k} value={k}>{NOTE[k]()}</option>)}
          </select>
          <input
            value={note.text}
            onChange={(e) => setNote({ ...note, text: e.target.value })}
            placeholder={t("messages.collab_annotate_placeholder")}
            aria-label={t("messages.collab_annotate_placeholder")}
            className="min-w-0 flex-1 rounded-control bg-field px-3 py-1.5 text-tree-row text-ink outline-none placeholder:text-ink-3"
          />
          <Button tone="secondary" onClick={() => setNote(null)}>{t("messages.collab_cancel")}</Button>
          <Button tone="primary" type="submit" busy={working === "note"} disabled={!note.text.trim()}>{t("messages.collab_annotate_save")}</Button>
        </form>
      )}
      {target && (m.kind === "relay_draft" && !m.returned_after_takeover && (
        agentChat ? (
          <span role="status" className="flex flex-wrap items-center gap-2 text-submeta text-ink-2">
            {t("messages.collab_relay_sent")}
            <CollabRouteConfirm key={target} to={agentChat}
              prompt={t("messages.collab_relay_prompt", { name: relayName })}
              label={t("messages.collab_open_relay")} />
          </span>
        ) :
        relay === null ? (
          /* opens relay-draft forwarding box on a collaboration message */
          <Button tone="secondary" icon="forward" onClick={() => setRelay("")}>{t("messages.collab_forward")}</Button>
        ) : (
          <form
            className="flex w-full min-w-0 flex-col gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              if (relaying || !relay.trim()) return;
              setRelaying(true);
              relayCollabDraft(groupId, m.id, relay.trim())
                .then(() => { setRelayedTo(target); setRelay(null); return onChanged(); })
                .catch((err) => toast(errorText(err)))
                .finally(() => setRelaying(false));
            }}
          >
            <p className="break-all text-submeta text-ink-2">{t("messages.collab_relay_target", { target: relayName })}</p>
            <textarea
              disabled={relaying}
              value={relay}
              onChange={(e) => setRelay(e.target.value)}
              rows={2}
              placeholder={t("messages.collab_forward_placeholder", { name: relayName })}
              aria-label={t("messages.collab_forward_placeholder", { name: relayName })}
              className="min-w-0 resize-none rounded-control bg-field px-3 py-2 text-tree-row text-ink outline-none placeholder:text-ink-3"
            />
            <div className="flex justify-end gap-2">
              <Button tone="secondary" disabled={relaying} onClick={cancel}>{t("messages.collab_cancel")}</Button>
              <Button tone="primary" type="submit" busy={relaying} disabled={!relay.trim()}>{t("messages.collab_relay_send")}</Button>
            </div>
          </form>
        )
      ))}
    </div>
  );
}
