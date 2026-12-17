// Group collaboration (#18605): the hub's first-party "collab" messaging source and its group routes under
// /api/v1/collab/ (server/internal/extmgr/collab_host.go). The Messages tab lists the groups through the generic
// messaging source; this module adds what only a group has: its members' seats, runs, budget and the owner's controls.
import { api, enc } from "./api";

export const COLLAB_SOURCE_ID = "collab";

export type CollabEndpointKind = "human_device" | "persona_conversation" | "coding_a2a" | "ensemble_relay";
export type CollabMemberKind = "human" | "persona_agent" | "coding_agent" | "leader_agent" | "personal_agent";
export type CollabMemberRole = "owner" | "chair" | "member" | "reviewer" | "observer";
export type CollabRunStatus = "queued" | "running" | "paused" | "waiting_decision" | "converged" | "stopped" | "aborted";

export interface CollabBinding {
  endpoint_kind: CollabEndpointKind;
  conversation_id?: string;
  /** wireids.AgentRef: a session on a machine. */
  agent_ref?: { machine: string; session: string };
  capabilities?: string[];
}

export interface CollabMember {
  group_id: string;
  participant_id: string;
  display_name: string;
  avatar?: string;
  kind: CollabMemberKind;
  role: CollabMemberRole;
  binding: CollabBinding;
  joined_at: string;
}

export interface CollabPolicy {
  mode: "linear" | "roundtable" | "review_panel" | "debate" | "pipeline";
  chair_id?: string;
  participant_order?: string[];
}

export interface CollabGroup {
  id: string;
  name: string;
  topic?: string;
  visibility: string;
  pinned?: boolean;
  default_policy: CollabPolicy;
  active_run_id?: string;
  epoch: number;
  created_at: string;
  updated_at: string;
}

export interface CollabTurn {
  run_id: string;
  epoch: number;
  turn_id: string;
  speaker_id: string;
  round: number;
}

export interface CollabRun {
  id: string;
  group_id: string;
  topic?: string;
  status: CollabRunStatus;
  roundtable_phase?: string;
  policy: CollabPolicy;
  epoch: number;
  current_round: number;
  causal_hops: number;
  active_turn?: CollabTurn;
  pending_queue?: string[];
  stop_reason?: string;
  started_at: string;
  updated_at: string;
}

export interface CollabAnnotation {
  id: string;
  actor_id: string;
  kind: "comment" | "critique" | "evidence" | "objection";
  target_revision: number;
  text: string;
  created_at: string;
}

export interface CollabMessage {
  id: string;
  group_id: string;
  run_id?: string;
  turn_id?: string;
  round?: number;
  epoch: number;
  position: number;
  revision: number;
  sender_id: string;
  sender_name: string;
  sender_kind: CollabMemberKind;
  kind: "statement" | "handoff" | "chair_summary" | "system" | "relay_draft";
  text: string;
  mentions?: string[];
  reply_to?: string;
  evidence_refs?: string[];
  annotations?: CollabAnnotation[];
  returned_after_takeover?: boolean;
  created_at: string;
}

export interface CollabBudget {
  group_id: string;
  max_group_hops: number;
  used_group_hops: number;
  max_group_tokens: number;
  used_group_tokens: number;
  max_run_tokens: number;
  used_run_tokens: number;
}

export interface CollabGroupDetail {
  group: CollabGroup;
  members: CollabMember[];
  active_run?: CollabRun;
  runs: CollabRun[];
  messages: CollabMessage[];
  budget?: CollabBudget;
}

export interface CollabMemberInput {
  participant_id: string;
  display_name: string;
  kind: CollabMemberKind;
  role: CollabMemberRole;
  binding: CollabBinding;
}

export interface CollabSetting {
  enabled: boolean;
  writable: boolean;
}

const groupPath = (id: string) => `/collab/groups/${enc(id)}`;

export const collabSetting = () => api<CollabSetting>("/settings/collab", { dedupe: false });

export const setCollabEnabled = (enabled: boolean) =>
  api<CollabSetting>("/settings/collab", { method: "PUT", json: { enabled } });

/** A Feishu destination is identified by its group and the exact message that receives replies. */
interface CollabLarkDestination {
  id: string;
  chat_id: string;
  chat_name?: string;
  root_id: string;
  mode: "chat" | "topic";
}

export interface CollabLarkRequest extends CollabLarkDestination {
  topic: string;
  members: string[];
}

export interface CollabLarkBinding extends CollabLarkDestination {
  group_id: string;
  summary?: { id: string; text: string };
  delivery_failed?: boolean;
}

export interface CollabLarkSetting {
  enabled: boolean;
  template_group_id: string;
  topics: number;
  /** Older servers lack per-request approval. They may only be switched off. */
  requests?: CollabLarkRequest[];
  bindings?: CollabLarkBinding[];
}

// The server owns every recipient, template membership and summary revision. Never send a client-edited
// destination or preview. Older servers reject enable_requests instead of silently granting blanket access.
export type CollabLarkChange =
  | { enable_requests: true; template_group_id: string }
  | { enabled: false }
  | { template_group_id: string }
  | { approve_request: string }
  | { reject_request: string }
  | { revoke_binding: string }
  | { share_summary: string }
  | { discard_summary: string };

export const collabLarkSetting = () => api<CollabLarkSetting>("/settings/collab/lark", { dedupe: false });

export const setCollabLark = (input: CollabLarkChange) =>
  api<CollabLarkSetting>("/settings/collab/lark", { method: "PUT", json: input });

export const listCollabGroups = () => api<{ groups: CollabGroup[] }>("/collab/groups", { dedupe: false });

export const collabGroup = (id: string) => api<CollabGroupDetail>(groupPath(id), { dedupe: false });

export const createCollabGroup = (input: { name: string; topic?: string; members: CollabMemberInput[] }) =>
  api<CollabGroupDetail>("/collab/groups", { method: "POST", json: input });

export const pauseCollabRun = (groupId: string, runId: string, reason = "") =>
  api<{ run?: CollabRun }>(`${groupPath(groupId)}/runs/${enc(runId)}/pause`, { method: "POST", json: { reason } });

export const stopCollabRun = (groupId: string, runId: string, reason = "") =>
  api<{ run?: CollabRun }>(`${groupPath(groupId)}/runs/${enc(runId)}/stop`, { method: "POST", json: { reason } });

/** Requests a chair turn. Sending still needs the owner's permission on the resulting card. */
export const requestCollabSummary = (groupId: string, runId: string) =>
  api<{ accepted: boolean }>(`${groupPath(groupId)}/runs/${enc(runId)}/summary`, { method: "POST", json: {} });

export const takeOverCollabGroup = (groupId: string, reason = "") =>
  api<{ run?: CollabRun }>(`${groupPath(groupId)}/takeover`, { method: "POST", json: { reason } });

export const startCollabRoundtable = (groupId: string, input: { topic: string; agenda?: string[] }) =>
  api<{ run: CollabRun }>(`${groupPath(groupId)}/roundtable`, { method: "POST", json: input });

export const annotateCollabMessage = (groupId: string, messageId: string, input: { kind: CollabAnnotation["kind"]; text: string; target_revision?: number }) =>
  api<{ message: CollabMessage }>(`${groupPath(groupId)}/messages/${enc(messageId)}/annotations`, { method: "POST", json: input });

/** Sends an annotated message back to the Agent that wrote it, with an optional note: the owner's explicit @ of the
 *  author, anchored to the message's current revision. */
export const requestCollabRevision = (groupId: string, messageId: string, note = "") =>
  api<{ message: CollabMessage; run?: CollabRun }>(`${groupPath(groupId)}/messages/${enc(messageId)}/request-revision`, { method: "POST", json: { note } });

export const relayCollabDraft = (groupId: string, messageId: string, text: string) =>
  api<unknown>(`${groupPath(groupId)}/messages/${enc(messageId)}/relay`, { method: "POST", json: { text } });

/** Optional assignments reserve their existing @ handles. Unassigned members use group-local handles. */
export const COLLAB_SEATS = [
  { id: "architect", role: "chair" },
  { id: "implementer", role: "member" },
  { id: "reviewer", role: "reviewer" },
  { id: "verifier", role: "reviewer" },
] as const satisfies readonly { id: string; role: CollabMemberRole }[];

export type CollabSeatId = (typeof COLLAB_SEATS)[number]["id"];

/** Messages that are part of the conversation, and late replies that arrived after the owner took over (folded). */
export function splitLateReplies(messages: readonly CollabMessage[]): { shown: CollabMessage[]; late: CollabMessage[] } {
  const shown: CollabMessage[] = [];
  const late: CollabMessage[] = [];
  for (const m of messages) (m.returned_after_takeover ? late : shown).push(m);
  return { shown, late };
}

/** The ids of members the owner can @: Agents that answer, not people or observers. */
export function mentionableMembers(members: readonly CollabMember[]): CollabMember[] {
  return members.filter((m) => m.kind !== "human" && m.role !== "observer");
}
