// Choose Agents first. Optional assignments keep their existing @ handles. Peers use local, non-identifying handles.
// The hub adds the owner. A new group receives neither conversation history nor permission to start work.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { providerLabel, refreshAgentSessions, useAgentList, type AgentSession } from "../../lib/agents";
import { errorText } from "../../lib/api";
import { COLLAB_SEATS, createCollabGroup, type CollabMemberInput, type CollabSeatId } from "../../lib/collab";
import { sessionTitle } from "../../lib/format";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Button, cx, Dialog, IconButton } from "../../ui/atoms";
import { CheckMark } from "../../ui/CheckMark";
import { Icon } from "../../ui/icons";
import { collectCodingSessions } from "./mixed-feed";

/** A relay uses the source-qualified personal Agent id, never its raw session key. */
export type SeatCandidate = { key: string; label: string; session: string } & (
  | { kind: "persona" | "coding"; machine: string }
  | { kind: "ensemble" }
);

const SEAT_LABEL: Record<CollabSeatId, () => string> = {
  architect: () => t("messages.collab_seat_architect"),
  implementer: () => t("messages.collab_seat_implementer"),
  reviewer: () => t("messages.collab_seat_reviewer"),
  verifier: () => t("messages.collab_seat_verifier"),
};

export function seatCandidates(
  conversations: readonly Session[],
  sessions: Record<string, Session[]>,
  personal: readonly AgentSession[] = [],
  summaries: readonly Session[] = [],
): SeatCandidate[] {
  const out: SeatCandidate[] = [];
  const seen = new Set<string>();
  const add = (s: Session, kind: "persona" | "coding") => {
    const key = `${kind}:${s.machine_id}/${s.session_id}`;
    if (!s.session_id || seen.has(key)) return;
    seen.add(key);
    out.push({ key, kind, label: sessionTitle({ ...s, cwd: "" }), machine: s.machine_id, session: s.session_id });
  };
  for (const s of conversations) if (!s.deleted && !s.archived) add(s, "persona");
  const persona = new Set(conversations.map((s) => `${s.machine_id}/${s.session_id}`));
  for (const s of collectCodingSessions(sessions, summaries)) {
    if (s.machine_id && !persona.has(`${s.machine_id}/${s.session_id}`)) add(s, "coding");
  }
  for (const s of personal) {
    const key = `ensemble:${s.id}`;
    if (!s.id || !s.canSend || seen.has(key)) continue;
    seen.add(key);
    const provider = providerLabel(s.provider);
    const label = s.title && s.title !== provider ? `${provider} · ${s.title}` : provider;
    out.push({ key, kind: "ensemble", label, session: s.id });
  }
  return out;
}

function candidateType(c: SeatCandidate) {
  if (c.kind === "persona") return t("messages.collab_candidate_persona");
  if (c.kind === "ensemble") return t("messages.collab_candidate_ensemble");
  return t("messages.collab_candidate_coding");
}

/** A writable personal chat does not imply permission to send automatically. */
export function seatMember(seat: (typeof COLLAB_SEATS)[number] | undefined, c: SeatCandidate, position = 1): CollabMemberInput {
  const displayName = seat ? `${SEAT_LABEL[seat.id]()} · ${c.label}` : c.label;
  const common = {
    participant_id: seat?.id ?? `member${position}`,
    display_name: [...displayName].slice(0, 200).join(""),
    role: seat?.role ?? "member",
  };
  switch (c.kind) {
    case "persona":
      return { ...common, kind: "persona_agent", binding: { endpoint_kind: "persona_conversation", conversation_id: c.session } };
    case "ensemble":
      return { ...common, kind: "personal_agent", binding: { endpoint_kind: "ensemble_relay", conversation_id: c.session } };
    case "coding":
      return { ...common, kind: "coding_agent", binding: { endpoint_kind: "coding_a2a", agent_ref: { machine: c.machine, session: c.session } } };
  }
}

const EMPTY: Session[] = [];
const NO_SESSIONS: Record<string, Session[]> = {};

type Selection = { key: string; seat?: CollabSeatId };
const MAX_MEMBERS = 32; // POST /collab/groups excludes the owner from this limit.

function AgentMark({ kind }: { kind: SeatCandidate["kind"] }) {
  return (
    <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-full",
      kind === "persona" ? "bg-accent-tint text-accent" : kind === "coding" ? "bg-green/10 text-green" : "bg-orange/10 text-orange")}>
      <Icon name={kind === "persona" ? "spark" : kind === "coding" ? "run" : "agent"} size={16} />
    </span>
  );
}

export function CollabGroupModal({ open, initialMemberKey, onClose, onCreated }: {
  open: boolean;
  initialMemberKey?: string;
  onClose: () => void;
  onCreated: (groupId: string) => void;
}) {
  const conversations = useStore((s) => s.assistant?.conversations ?? EMPTY);
  const sessions = useStore((s) => s.sessions ?? NO_SESSIONS);
  const summaries = useStore((s) => s.sessionSummaries ?? EMPTY);
  const personal = useAgentList();
  useEffect(() => {
    if (open && !personal.loaded) void refreshAgentSessions(false);
  }, [open, personal.loaded]);
  const candidates = useMemo(() => seatCandidates(conversations, sessions, personal.sessions, summaries),
    [conversations, sessions, personal.sessions, summaries]);
  const [name, setName] = useState("");
  const [topic, setTopic] = useState("");
  const [search, setSearch] = useState("");
  const [selected, setSelected] = useState<Selection[]>(() => initialMemberKey ? [{ key: initialMemberKey }] : []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const byKey = useMemo(() => new Map(candidates.map((c) => [c.key, c])), [candidates]);
  const query = search.trim().toLowerCase();
  const visible = query ? candidates.filter((c) => `${c.label} ${candidateType(c)}`.toLowerCase().includes(query)) : candidates;
  // Checkbox values are the owner's local choices. Reconfirming one cannot drop its assigned role.
  const cancel = (key: string) => setSelected((prev) => prev.filter((s) => s.key !== key));
  const confirm = (e: React.ChangeEvent<HTMLInputElement>) => {
    const { checked, value: key } = e.currentTarget;
    if (!checked) return cancel(key);
    if (!byKey.has(key)) return;
    setSelected((prev) => prev.length >= MAX_MEMBERS || prev.some((s) => s.key === key)
      ? prev : [...prev, { key }]);
  };
  const assign = (key: string, seatId: string) => {
    const seat = COLLAB_SEATS.find((s) => s.id === seatId);
    setSelected((prev) => {
      if (seat && (prev.some((s) => s.seat === seat.id) || (seat.role === "chair" && byKey.get(key)?.kind === "ensemble"))) return prev;
      return prev.map((s) => s.key === key ? { key, seat: seat?.id } : s);
    });
  };
  const members = selected.flatMap(({ key, seat }, i) => {
    const candidate = byKey.get(key);
    return candidate ? [seatMember(COLLAB_SEATS.find((s) => s.id === seat), candidate, i + 1)] : [];
  });
  // Keep an unavailable selection visible until explicitly removed, even if a list refresh races the dialog.
  const stale = selected.length !== members.length;
  const canCreate = name.trim() !== "" && members.length > 0 && !stale && !busy;

  const create = async () => {
    if (!canCreate) return;
    setBusy(true);
    setError("");
    try {
      const d = await createCollabGroup({ name: name.trim(), topic: topic.trim() || undefined, members });
      setName("");
      setTopic("");
      setSelected([]);
      setSearch("");
      onCreated(d.group.id);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={() => { if (!busy) onClose(); }}
      title={t("messages.collab_new_group")}
      width={740}
      footer={(
        <div className="flex justify-end gap-2">
          <Button tone="secondary" disabled={busy} onClick={onClose}>{t("messages.collab_cancel")}</Button>
          <Button tone="accent" busy={busy} disabled={!canCreate} onClick={() => void create()}>{t("messages.collab_create")}</Button>
        </div>
      )}
    >
      <fieldset disabled={busy} className="flex min-w-0 flex-col gap-3">
        <div className="grid min-w-0 gap-3 sm:grid-cols-2">
          <label className="flex min-w-0 flex-col gap-1">
            <span className="text-submeta text-ink-2">{t("messages.collab_group_name")}</span>
            <input value={name} onChange={(e) => setName(e.target.value)}
              className="min-w-0 rounded-control bg-field px-3 py-2 text-tree-row text-ink placeholder:text-ink-3"
              placeholder={t("messages.collab_group_name_placeholder")} />
          </label>
          <label className="flex min-w-0 flex-col gap-1">
            <span className="text-submeta text-ink-2">{t("messages.collab_group_topic")}</span>
            <input value={topic} onChange={(e) => setTopic(e.target.value)}
              className="min-w-0 rounded-control bg-field px-3 py-2 text-tree-row text-ink placeholder:text-ink-3" />
          </label>
        </div>
        <div className="grid min-w-0 divide-y divide-line rounded-card border border-line sm:grid-cols-2 sm:divide-x sm:divide-y-0">
          <div className="flex min-w-0 flex-col gap-2 p-3">
            <label className="flex h-8 shrink-0 items-center gap-2 rounded-control bg-field px-2.5 focus-within:ring-1 focus-within:ring-accent">
              <Icon name="search" size={14} className="shrink-0 text-ink-3" />
              <input type="search" value={search} onChange={(e) => setSearch(e.target.value)}
                aria-label={t("messages.collab_search")} placeholder={t("messages.collab_search")}
                className="min-w-0 flex-1 bg-transparent text-tree-row text-ink outline-none placeholder:text-ink-3" />
            </label>
            <div role="group" aria-label={t("messages.collab_seats")} className="max-h-40 space-y-1 overflow-y-auto sm:h-64 sm:max-h-64">
              {visible.map((c) => {
                const checked = selected.some((s) => s.key === c.key);
                return (
                  <label key={c.key} data-collab-candidate={c.key}
                    className={cx("flex w-full cursor-pointer items-center gap-2.5 rounded-control p-2 text-left focus-within:ring-1 focus-within:ring-inset focus-within:ring-accent has-disabled:cursor-default has-disabled:opacity-50",
                      checked ? "bg-accent/10" : "hover:bg-hover")}>
                    <input type="checkbox" name="member" value={c.key} checked={checked} className="sr-only"
                      disabled={!checked && selected.length >= MAX_MEMBERS} onChange={confirm} />
                    <AgentMark kind={c.kind} />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-tree-row font-medium text-ink" title={c.label}>{c.label}</span>
                      <span className="block truncate text-submeta text-ink-2">{candidateType(c)}</span>
                    </span>
                    <CheckMark on={checked} round />
                  </label>
                );
              })}
              {query && !visible.length && <p role="status" className="p-3 text-center text-submeta text-ink-2">{t("messages.empty_no_match")}</p>}
              {personal.error && <p role="status" className="text-submeta text-ink-2">{t("messages.collab_personal_unavailable")}</p>}
              {personal.loaded && !candidates.length && !query && <p role="status" className="text-submeta text-ink-2">{t("messages.collab_no_candidates")}</p>}
            </div>
          </div>
          <div className="flex min-w-0 flex-col gap-2 p-3">
            <div className="flex items-center justify-between gap-2 sm:h-8">
              <span className="text-tree-row font-semibold text-ink" aria-live="polite">{t("messages.collab_selected", { count: selected.length })}</span>
              <span className="text-submeta text-ink-2">{t("messages.collab_optional_roles")}</span>
            </div>
            <div className="max-h-40 overflow-y-auto sm:h-64 sm:max-h-64">
              {!selected.length && (
                <div className="flex h-full flex-col items-center justify-center gap-2 p-2 text-center text-submeta text-ink-3">
                  <Icon name="users" size={24} />
                  {t("messages.collab_pick_members")}
                </div>
              )}
              {selected.map(({ key, seat }, i) => {
                const c = byKey.get(key);
                const label = c?.label ?? t("messages.collab_member_unavailable");
                const roles = COLLAB_SEATS.map(({ id, role }) => ({
                  key: id,
                  label: SEAT_LABEL[id](),
                  disabled: (role === "chair" && c?.kind === "ensemble")
                    || selected.some((other) => other.key !== key && other.seat === id),
                }));
                return (
                  <div key={key} data-collab-selected={key} className="flex min-w-0 items-center gap-2 border-b border-line py-2 last:border-0">
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-tree-row font-medium text-ink" title={label}>{label}</p>
                      <p className="truncate text-submeta text-ink-3">@{seat ?? `member${i + 1}`}</p>
                    </div>
                    <select value={seat ?? ""} disabled={!c} onChange={(e) => assign(key, e.target.value)}
                      aria-label={t("messages.collab_assign_role", { name: label })}
                      className="max-w-1/2 rounded-control bg-field px-2 py-1.5 text-submeta text-ink">
                      <option value="">{t("messages.collab_peer")}</option>
                      {roles.map((c) => (
                        <option key={c.key} value={c.key} disabled={c.disabled}>{c.label}</option>
                      ))}
                    </select>
                    <IconButton icon="x" label={t("messages.collab_remove_member", { name: label })} size={24} iconSize={13} onClick={() => cancel(key)} />
                  </div>
                );
              })}
            </div>
          </div>
        </div>
        <div className="space-y-1 text-submeta text-ink-2">
          <p>{t("messages.collab_seats_hint")}</p>
          {members.some((m) => m.kind === "personal_agent") && <p>{t("messages.collab_relay_hint")}</p>}
          {selected.length >= MAX_MEMBERS && <p role="status">{t("messages.collab_member_limit", { count: MAX_MEMBERS })}</p>}
          {stale && <p role="alert" className="text-red">{t("messages.collab_member_unavailable")}</p>}
        </div>
        {error && <p role="alert" className="text-submeta text-red">{error}</p>}
      </fieldset>
    </Dialog>
  );
}
