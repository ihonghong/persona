// Auto-join rules under the Feishu bot's Join online meetings (docs/web/web.md "Auto-join rules"): which meetings
// Persona joins without the owner picking each one. Every rule is off until the owner turns it on; with Join online
// meetings off the rows stay, inactive, saying why. A change shows at once and is sent whole (PUT
// /api/v1/meetings/rules); a refusal puts back what the hub keeps. The meetings the rules booked are listed with Skip.
// The whole block is an optional placement (`module/lark/meeting-auto-join`, meeting-auto-join-placements.ts), hidden
// until the owner turns it on in Settings › Labs: every control here is bound to it and shows only under it.
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { clock } from "../../../lib/format";
import type { MeetingBooking, MeetingRuleKind, MeetingRuleSet } from "../../../lib/meetings-wire";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { usePublicUIPlacements, type PublicPlacements } from "../../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import { PHONE, useMedia } from "../../../lib/viewport";
import { Button, cx, Switch, toast } from "../../../ui/atoms";
import { settingsInputClass } from "../SettingsParts";
import { MEETING_AUTO_JOIN, projectMeetingAutoJoin } from "./meeting-auto-join-placements";
import {
  anyRuleOn, keywordsProblem, keywordsText, parseKeywords, readCalendar, readMatches, readRules, ruleOf, saveRules, SHOWN_MATCHES,
  skipMatch, withRule, type RulesRead,
} from "./meeting-rules";

/** How long after a change the matches are read again: the hub may read the calendar first. */
const REREAD_MS = 4_000;

/** The rules, in the hub's order. */
const RULES: readonly { kind: MeetingRuleKind }[] = [{ kind: "organizer" }, { kind: "title" }, { kind: "accepted" }];

const RULE_TITLE: Record<MeetingRuleKind, string> = {
  organizer: "settings-feishubot.rules_organizer",
  title: "settings-feishubot.rules_title",
  accepted: "settings-feishubot.rules_accepted",
};

const RULE_HINT: Record<MeetingRuleKind, string> = {
  organizer: "settings-feishubot.rules_organizer_hint",
  title: "settings-feishubot.rules_title_hint",
  accepted: "settings-feishubot.rules_accepted_hint",
};

const MATCH_WHY: Record<MeetingRuleKind, string> = {
  organizer: "settings-feishubot.rules_match_organizer",
  title: "settings-feishubot.rules_match_title",
  accepted: "settings-feishubot.rules_match_accepted",
};

type Save = (next: MeetingRuleSet) => Promise<boolean | undefined>;

/** What the rules' placement is read from: the owner's layout and this window's form factor. */
function usePlacementInputs(): [PublicPlacements | undefined, UIPlacementFormFactor] {
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  return [placements, phone ? "compact" : "regular"];
}

/** One settings line, as the bot's other rows are drawn: a label and its hint, and what goes on its right. */
function Line({ label, hint, muted, children }: { label: React.ReactNode; hint?: React.ReactNode; muted?: boolean; children?: React.ReactNode }) {
  return (
    <div data-row="" className="flex items-center gap-3 px-4 py-2.5">
      <div className="min-w-0 flex-1">
        <div data-row-label="" className={cx("whitespace-normal text-meta leading-snug", muted ? "text-ink-2" : "text-ink")}>{label}</div>
        {hint && <div data-row-hint="" className="mt-0.5 whitespace-normal break-words text-submeta leading-snug text-ink-3">{hint}</div>}
      </div>
      {children !== undefined && <div className="flex shrink-0 items-center gap-2">{children}</div>}
    </div>
  );
}

export function MeetingRules({ client, joinOn, busy }: { client: ScopedAssistantClient; joinOn: boolean; busy?: boolean }) {
  const [placements, formFactor] = usePlacementInputs();
  const placed = useMemo(() => projectMeetingAutoJoin(placements, formFactor), [placements, formFactor]);
  if (!placed.shown) return null;
  // Indented under Join online meetings: the rows start where its text does.
  return (
    <div data-meeting-rules="" className="divide-y divide-line pl-7">
      {placed.shown && joinOn && <RulesEditor data-ui-placement={MEETING_AUTO_JOIN} client={client} busy={busy} />}
      {!joinOn && <Line muted label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_needs_join")} />}
    </div>
  );
}

function RulesEditor({ client, busy }: { client: ScopedAssistantClient; busy?: boolean }) {
  const [placements, formFactor] = usePlacementInputs();
  const placed = useMemo(() => projectMeetingAutoJoin(placements, formFactor), [placements, formFactor]);
  const [read, setRead] = useState<RulesRead | { state: "loading" }>({ state: "loading" });
  const [saving, setSaving] = useState(false);
  const [all, setAll] = useState(false);
  const alive = useRef(true);
  const timer = useRef<number | undefined>(undefined);

  const load = useCallback(async (quiet: boolean) => {
    if (!quiet) setRead({ state: "loading" });
    const r = await readRules(client, quiet);
    if (!alive.current) return;
    setRead((cur) => (quiet && r.state !== "ready" ? cur : r));
  }, [client]);
  const rereadMatches = useCallback(async () => {
    try {
      const matches = await readMatches(client);
      if (alive.current) setRead((cur) => (cur.state === "ready" ? { ...cur, matches } : cur));
    } catch {
      // the list keeps what it shows; the next visit reads it again
    }
  }, [client]);

  useEffect(() => {
    alive.current = true;
    void load(false);
    const shown = () => document.visibilityState === "visible" && void load(true);
    document.addEventListener("visibilitychange", shown);
    return () => {
      alive.current = false;
      window.clearTimeout(timer.current);
      document.removeEventListener("visibilitychange", shown);
    };
  }, [load]);

  if (read.state === "hidden") return null;
  if (read.state === "loading") return <Line muted label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_loading")} />;
  if (read.state === "failed") {
    const retry = () => void load(false);
    return (
      <Line label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_failed")}>
        {placed.shown && <Button data-ui-placement={MEETING_AUTO_JOIN} icon="retry" onClick={retry}>{t("settings-feishubot.rules_retry")}</Button>}
      </Line>
    );
  }

  const set = read.set;
  const save: Save = async (next) => {
    const before = read;
    setRead({ ...read, set: next }); // shown at once; put back if the hub refuses
    setSaving(true);
    try {
      const kept = await saveRules(client, next);
      if (!alive.current) return;
      setRead((cur) => (cur.state === "ready" ? { ...cur, set: kept } : cur));
      void rereadMatches();
      if (anyRuleOn(kept) && before.calendar === "unknown") {
        // the first rule turned on here: whether the calendar can be read is asked now, so Coming up says so at once
        void readCalendar(client).then((calendar) => {
          if (alive.current) setRead((cur) => (cur.state === "ready" ? { ...cur, calendar } : cur));
        });
      }
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => void rereadMatches(), REREAD_MS);
      return true;
    } catch (e) {
      if (alive.current) setRead(before);
      toast(t("settings-feishubot.rules_save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      if (alive.current) setSaving(false);
    }
  };
  const skip = async (b: MeetingBooking) => {
    setRead((cur) => (cur.state === "ready" ? { ...cur, matches: cur.matches.filter((m) => m.id !== b.id) } : cur));
    try {
      await skipMatch(client, b.id);
    } catch (e) {
      toast(t("settings-feishubot.rules_skip_failed", { error: errorText(e) }), "error");
      void rereadMatches();
    }
  };
  const off = busy || saving;
  // The exclusions: a switch on keeps those meetings out of every rule.
  const keepPrivateOut = (on: boolean) => void save({ ...set, include_private: !on });
  const keepUnansweredOut = (on: boolean) => void save({ ...set, include_unanswered: !on });
  const expand = () => setAll(true);
  const matches = read.matches;
  const listed = all ? matches : matches.slice(0, SHOWN_MATCHES);
  const more = matches.length - listed.length;

  return (
    <>
      <Line label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_intro")} />
      {RULES.map((r) => placed.shown && <RuleLine key={r.kind} kind={r.kind} set={set} disabled={off} save={save} />)}
      <div data-rules-exclusions="" className="divide-y divide-line">
        <Line muted label={t("settings-feishubot.rules_never")} hint={t("settings-feishubot.rules_declined")} />
        <KeywordsRow
          label={t("settings-feishubot.rules_exclude")}
          hint={t("settings-feishubot.rules_exclude_hint")}
          words={set.exclude_keywords ?? []}
          placeholder={t("settings-feishubot.rules_exclude_placeholder")}
          disabled={off}
          save={(words) => save({ ...set, exclude_keywords: words })}
        />
        <Line label={t("settings-feishubot.rules_skip_private")} hint={t("settings-feishubot.rules_skip_private_hint")}>
          {placed.shown && (
            <Switch data-ui-placement={MEETING_AUTO_JOIN} on={!set.include_private} disabled={off} label={t("settings-feishubot.rules_skip_private")}
              onChange={keepPrivateOut} />
          )}
        </Line>
        <Line label={t("settings-feishubot.rules_skip_unanswered")} hint={t("settings-feishubot.rules_skip_unanswered_hint")}>
          {placed.shown && (
            <Switch data-ui-placement={MEETING_AUTO_JOIN} on={!set.include_unanswered} disabled={off} label={t("settings-feishubot.rules_skip_unanswered")}
              onChange={keepUnansweredOut} />
          )}
        </Line>
      </div>
      {anyRuleOn(set) && (
        <div data-rules-matches="" className="divide-y divide-line">
          <Line muted label={t("settings-feishubot.rules_coming_up")}
            hint={read.calendar === "needs_grant" ? <span className="text-orange">{t("settings-feishubot.rules_calendar_needed")}</span>
              : read.calendar === "unavailable" ? <span className="text-orange">{t("settings-feishubot.rules_calendar_unavailable")}</span>
                : matches.length === 0 ? t("settings-feishubot.rules_no_matches") : t("settings-feishubot.rules_coming_up_hint")} />
          {listed.map((b) => {
            const name = b.title?.trim() || b.meeting_display || t("settings-feishubot.rules_unnamed");
            const why = b.rule ? t(MATCH_WHY[b.rule]) : "";
            const when = clock(b.next?.start);
            return (
              <Line key={b.id} label={name} hint={why ? t("settings-feishubot.rules_match_line", { when, why }) : when}>
                {placed.shown && (
                  <Button data-ui-placement={MEETING_AUTO_JOIN} disabled={off} onClick={() => void skip(b)} title={t("settings-feishubot.rules_skip_hint")}>
                    {t("settings-feishubot.rules_skip")}
                  </Button>
                )}
              </Line>
            );
          })}
          {more > 0 && (
            <Line muted label={t("settings-feishubot.rules_more", { count: more })}>
              {placed.shown && <Button data-ui-placement={MEETING_AUTO_JOIN} onClick={expand}>{t("settings-feishubot.rules_show_all")}</Button>}
            </Line>
          )}
        </div>
      )}
    </>
  );
}

/** One rule's line with its switch. The title rule is on only with a keyword, so turning it on without one opens the
 *  field first and sends nothing. */
function RuleLine({ kind, set, disabled, save }: { kind: MeetingRuleKind; set: MeetingRuleSet; disabled: boolean; save: Save }) {
  const [placements, formFactor] = usePlacementInputs();
  const placed = useMemo(() => projectMeetingAutoJoin(placements, formFactor), [placements, formFactor]);
  const rule = ruleOf(set, kind);
  const words = rule.keywords ?? [];
  const [wanted, setWanted] = useState(false); // the title rule turned on, waiting for its first keyword
  const on = (rule.on ?? false) || wanted;
  const title = t(RULE_TITLE[kind]);
  const toggleRule = (next: boolean) => {
    if (kind === "title" && next && words.length === 0) return setWanted(true);
    if (kind === "title" && !next && wanted && !rule.on) return setWanted(false); // never sent: nothing to put back
    setWanted(false);
    void save(withRule(set, kind, { on: next }));
  };
  return (
    <>
      <Line label={title} hint={t(RULE_HINT[kind])}>
        {placed.shown && <Switch data-ui-placement={MEETING_AUTO_JOIN} on={on} disabled={disabled} label={title} onChange={toggleRule} />}
      </Line>
      {kind === "title" && on && (
        <div className="pl-7">
          <KeywordsRow
            label={t("settings-feishubot.rules_keywords")}
            hint={t(wanted ? "settings-feishubot.rules_keywords_needed" : "settings-feishubot.rules_keywords_hint")}
            words={words}
            placeholder={t("settings-feishubot.rules_keywords_placeholder")}
            disabled={disabled}
            autoFocus={wanted}
            save={async (next) => {
              if (next.length === 0) {
                setWanted(false);
                return save(withRule(set, "title", { on: false, keywords: [] }));
              }
              const ok = await save(withRule(set, "title", { on: true, keywords: next }));
              if (ok) setWanted(false);
              return ok;
            }}
          />
        </div>
      )}
    </>
  );
}

/** A keyword list typed in one field, sent with Save (or Enter) once it differs from what is kept. */
function KeywordsRow({ label, hint, words, placeholder, disabled, save, autoFocus }: {
  label: string;
  hint: string;
  words: readonly string[];
  placeholder: string;
  disabled: boolean;
  save: (words: string[]) => Promise<boolean | undefined>;
  autoFocus?: boolean;
}) {
  const kept = keywordsText(words);
  const [text, setText] = useState(kept);
  const [editing, setEditing] = useState(false);
  useEffect(() => {
    if (!editing) setText(kept);
  }, [kept, editing]);
  const parsed = parseKeywords(text);
  const problem = keywordsProblem(parsed);
  const changed = keywordsText(parsed) !== kept;
  const send = async () => {
    if (!changed || problem || disabled) return;
    if (await save(parsed)) setEditing(false);
  };
  const id = useId();
  // The label and its hint above, the field and Save below: the settings column is narrow at every width.
  return (
    <div data-row="" className="px-4 py-2.5">
      <label htmlFor={id} className="block text-meta text-ink">{label}</label>
      <div id={`${id}-hint`} className={cx("mt-0.5 text-submeta leading-snug", problem ? "text-red" : "text-ink-3")}>
        {problem ? t(problem === "count" ? "settings-feishubot.rules_keywords_over_count" : "settings-feishubot.rules_keywords_over_length") : hint}
      </div>
      <div className="mt-2 flex items-center gap-2">
        <input
          id={id}
          aria-describedby={`${id}-hint`}
          className={cx(settingsInputClass, "min-w-0 flex-1")}
          value={text}
          disabled={disabled}
          autoFocus={autoFocus}
          placeholder={placeholder}
          onChange={(e) => {
            setEditing(true);
            setText(e.target.value);
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              void send();
            }
          }}
        />
        <Button tone="primary" disabled={!changed || Boolean(problem) || disabled} onClick={() => void send()}>
          {t("settings-feishubot.rules_save")}
        </Button>
      </div>
    </div>
  );
}
