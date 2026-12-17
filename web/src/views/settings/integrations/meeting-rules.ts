// The owner's auto-join rules as the Feishu bot's settings show them (docs/web/web.md "Auto-join rules"; the hub's
// rules: docs/protocol/protocol.md "Auto-join rules", wire schema/wire/meetings.schema.json). The hub decides what a rule
// matches and books; this file reads and writes the rule set and the bookings the rules made, and keeps the edits the
// page makes to a set before it is sent. Every request goes through the bot's assistant (its scoped client).
import { ApiError } from "../../../lib/api";
import {
  MEETING_RULE_KINDS, meetingProviderID,
  type MeetingBooking, type MeetingBookings, type MeetingRule, type MeetingRuleKind, type MeetingRuleSet, type MeetingRuleSets,
  type MeetingsUpcoming,
} from "../../../lib/meetings-wire";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";

/** The provider these settings are for: the Feishu meeting bot. */
export const FEISHU_PROVIDER = meetingProviderID("feishu");

/** The most keywords one list takes, and the longest (the hub refuses more). */
export const MAX_KEYWORDS = 20;
export const MAX_KEYWORD_LENGTH = 40;

/** How many upcoming rule bookings the page lists before it says how many more there are. */
export const SHOWN_MATCHES = 5;

/** The keywords typed in one field: split at commas (any script's) and semicolons, trimmed, without repeats in any case. */
export function parseKeywords(text: string): string[] {
  const words: string[] = [];
  for (const raw of text.split(/[,，、;；\n]/)) {
    const w = raw.trim().replace(/\s+/g, " ");
    if (w && !words.some((x) => x.toLowerCase() === w.toLowerCase())) words.push(w);
  }
  return words;
}

/** Keywords as one field shows them. */
export function keywordsText(words: readonly string[] | undefined): string {
  return (words ?? []).join(", ");
}

/** Why a keyword list cannot be sent ("" when it can): too many words, or one too long. */
export function keywordsProblem(words: readonly string[]): "count" | "length" | "" {
  if (words.length > MAX_KEYWORDS) return "count";
  if (words.some((w) => [...w].length > MAX_KEYWORD_LENGTH)) return "length";
  return "";
}

/** The rule of kind in set (off when the hub listed none). */
export function ruleOf(set: MeetingRuleSet, kind: MeetingRuleKind): MeetingRule {
  return set.rules.find((r) => r.kind === kind) ?? { kind };
}

/** set with the rule of kind changed by patch: every known kind listed once, in the hub's order. */
export function withRule(set: MeetingRuleSet, kind: MeetingRuleKind, patch: Partial<MeetingRule>): MeetingRuleSet {
  return { ...set, rules: MEETING_RULE_KINDS.map((k) => (k === kind ? { ...ruleOf(set, k), ...patch, kind: k } : ruleOf(set, k))) };
}

/** Whether a rule of set joins meetings (a title rule only with a keyword). */
export function anyRuleOn(set: MeetingRuleSet): boolean {
  return set.rules.some((r) => r.on && (r.kind !== "title" || (r.keywords?.length ?? 0) > 0));
}

/** The rule bookings at the provider, by their next meeting's start (as the hub lists them). */
export function ruleMatches(bookings: readonly MeetingBooking[], provider = FEISHU_PROVIDER): MeetingBooking[] {
  return bookings.filter((b) => b.source === "rule" && b.provider === provider && b.next);
}

/** Whether the hub reads the owner's Feishu calendar, which the rules match against: unknown until asked (no rule on). */
export type CalendarRead = "ready" | "needs_grant" | "unavailable" | "unknown";

export type RulesRead =
  | { state: "hidden" }
  | { state: "failed" }
  | { state: "ready"; set: MeetingRuleSet; matches: MeetingBooking[]; calendar: CalendarRead };

/** Whether a refusal means this hub has no rules to show here: an older hub (no such route), not the owner's own
 *  device, or no provider joining meetings. */
function hides(e: unknown): boolean {
  return e instanceof ApiError && (e.status === 404 || e.status === 403 || e.code === "meetings_off" || e.code === "forbidden");
}

/** The Feishu rule set, the bookings its rules made, and whether the hub can read the calendar they match against. */
export async function readRules(client: ScopedAssistantClient, fresh = false): Promise<RulesRead> {
  let sets: MeetingRuleSets;
  try {
    sets = await client.read<MeetingRuleSets>("/meetings/rules", { fresh });
  } catch (e) {
    if (hides(e)) return { state: "hidden" };
    return { state: "failed" };
  }
  const set = sets.sets?.find((s) => s.provider === FEISHU_PROVIDER);
  if (!set) return { state: "hidden" };
  const [bookings, calendar] = await Promise.all([
    client.read<MeetingBookings>("/meetings/bookings", { fresh }).then((b) => ruleMatches(b.bookings ?? []), () => null),
    anyRuleOn(set) ? readCalendar(client) : Promise.resolve<CalendarRead>("unknown"),
  ]);
  if (bookings === null) return { state: "failed" };
  return { state: "ready", set, matches: bookings, calendar };
}

/** Whether the hub reads the owner's Feishu calendar (the rules match against it): ready, waiting for the owner to
 *  allow it, or not offered on this server. */
export async function readCalendar(client: ScopedAssistantClient): Promise<CalendarRead> {
  try {
    const up = await client.read<MeetingsUpcoming>("/meetings/upcoming?days=1", { fresh: true });
    const p = up.providers?.find((x) => x.provider === FEISHU_PROVIDER);
    if (!p) return "unknown";
    if (p.calendar === "ready" || p.calendar === "needs_grant" || p.calendar === "unavailable") return p.calendar;
    return "unknown";
  } catch {
    return "unknown";
  }
}

/** Sends set and answers it as the hub kept it. */
export function saveRules(client: ScopedAssistantClient, set: MeetingRuleSet): Promise<MeetingRuleSet> {
  return client.request<MeetingRuleSet>("/meetings/rules", { method: "PUT", json: set });
}

/** The bookings the rules made now (read again, never an earlier answer). */
export async function readMatches(client: ScopedAssistantClient): Promise<MeetingBooking[]> {
  const b = await client.read<MeetingBookings>("/meetings/bookings", { fresh: true });
  return ruleMatches(b.bookings ?? []);
}

/** Skips one rule booking: it goes, and no rule books that meeting again. */
export async function skipMatch(client: ScopedAssistantClient, id: MeetingBooking["id"]): Promise<void> {
  await client.request<MeetingBooking>(`/meetings/bookings/${encodeURIComponent(id)}/skip`, { method: "POST", json: {} });
}
