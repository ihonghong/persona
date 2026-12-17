// One urgent call in its conversation (docs/assistant/urgent-call.md): a pill like an answered card's ("Urgent call ·
// answered · 2 min 5 s"), opening to why Persona called, what came of it and what was said. Loaded with the first call.
import { useState } from "react";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import { requestVoiceCall } from "../../lib/voice-request";
import type { FeedItem } from "../../lib/feed";
import { duration } from "../../lib/format";
import { Button, Collapse, cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import type { UrgentCall } from "./urgent-calls";

/** The row's words for how the call went. */
export function callSummary(c: UrgentCall): string {
  switch (c.state) {
    case "answered":
    case "ended":
      return c.seconds ? t("assistant-urgentcall.answered_for", { duration: duration(c.seconds * 1000) }) : t("assistant-urgentcall.answered");
    case "missed":
      return (c.attempt ?? 1) > 1 ? t("assistant-urgentcall.missed_twice") : t("assistant-urgentcall.missed");
    case "declined":
      return t("assistant-urgentcall.declined");
    case "cancelled":
      return t("assistant-urgentcall.cancelled");
    default:
      return t("assistant-urgentcall.ringing");
  }
}

export function UrgentCallLine({ item }: { item: FeedItem }) {
  const [open, setOpen] = useState(false);
  const c = item.body as unknown as UrgentCall;
  const [feedback, setFeedback] = useState<UrgentCall["feedback"]>(c.feedback);
  const [savingFeedback, setSavingFeedback] = useState(false);
  const [tightened, setTightened] = useState(false);
  const currentFeedback = feedback ?? c.feedback;
  const askFeedback = c.state === "ended" && c.feedback_prompted === true && !currentFeedback;

  const submitFeedback = async (verdict: "worth_it" | "push_enough") => {
    if (savingFeedback) return;
    setSavingFeedback(true);
    try {
      const res = await api<{ feedback?: "worth_it" | "push_enough"; auto_tightened?: unknown }>(
        `/assistant/calls/${encodeURIComponent(c.id)}/feedback`,
        { method: "POST", json: { verdict } },
      );
      setFeedback(res.feedback ?? verdict);
      if (res.auto_tightened) setTightened(true);
    } catch {
      // Keep buttons available to retry on transient failure.
    } finally {
      setSavingFeedback(false);
    }
  };
  const confirm = () => void submitFeedback("worth_it");
  const dismiss = () => void submitFeedback("push_enough");
  const why = c.rule?.text || (c.why === "owner_asked" ? t("assistant-urgentcall.you_asked") : "");
  const what = c.happening || c.body || "";
  // a missed urgent call is called back here, in its conversation (#20818): the reminders stop (seen) and a voice call
  // starts on this page (lib/voice-request.ts, inside this click)
  const callBack = c.state === "missed" && c.why !== "review" && c.machine_id ? c.machine_id : "";
  const row = (
    <div className="flex max-w-full flex-col gap-1.5 self-start">
      <div className={cx("flex max-w-full flex-col self-start bg-field text-label text-ink-2", open ? "w-full rounded-card" : "rounded-full")}>
        <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="flex min-w-0 items-center gap-1.5 px-3 py-1.5 text-left enabled:cursor-pointer">
          <Icon name="hangUp" size={12} className="shrink-0" />
          <span className="max-w-[45%] shrink-0 truncate">{t("assistant-urgentcall.call", { title: c.title })}</span>
          <span className="min-w-0 flex-1 truncate">· {callSummary(c)}</span>
          <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3 transition-transform duration-200" style={{ transform: open ? "rotate(90deg)" : "none" }} />
        </button>
        <Collapse open={open} lazy>
          <div className="flex flex-col gap-2.5 px-3 pt-0.5 pb-2.5 select-text" data-testid="urgent-call-detail">
            {(why || what) && (
              <div className="flex flex-col gap-0.5 whitespace-pre-wrap [overflow-wrap:anywhere]">
                <div className="font-medium text-ink-3">{t("assistant-urgentcall.why")}</div>
                {why && <div className="text-meta leading-[1.55] text-ink">{why}</div>}
                {what && <div className="text-meta leading-[1.55] text-ink">{what}</div>}
              </div>
            )}
            {c.outcome && (
              <div className="flex flex-col gap-0.5 whitespace-pre-wrap [overflow-wrap:anywhere]">
                <div className="font-medium text-ink-3">{t("assistant-urgentcall.outcome")}</div>
                <div className="text-meta leading-[1.55] text-ink">{c.outcome}</div>
              </div>
            )}
            {c.transcript && (
              <div className="flex flex-col gap-0.5 whitespace-pre-wrap [overflow-wrap:anywhere]">
                <div className="font-medium text-ink-3">{t("assistant-urgentcall.transcript")}</div>
                <div className="text-meta leading-[1.55] text-ink">{c.transcript}</div>
              </div>
            )}
          </div>
        </Collapse>
      </div>
      {askFeedback && (
        <div data-testid="urgent-call-feedback" className="flex flex-wrap items-center gap-2 rounded-card bg-field px-3 py-2 text-label text-ink-2">
          <span>{t("assistant-urgentcall.feedback_question")}</span>
          <div className="flex flex-wrap gap-1.5">
            <button
              type="button"
              disabled={savingFeedback}
              data-testid="urgent-call-feedback-worth"
              onClick={confirm}
              className="rounded-control bg-surface px-2.5 py-1 text-label font-medium text-ink shadow-hairline disabled:opacity-50"
            >
              {t("assistant-urgentcall.feedback_worth_it")}
            </button>
            <button
              type="button"
              disabled={savingFeedback}
              data-testid="urgent-call-feedback-push"
              onClick={dismiss}
              className="rounded-control bg-surface px-2.5 py-1 text-label font-medium text-ink-2 shadow-hairline disabled:opacity-50"
            >
              {t("assistant-urgentcall.feedback_push_enough")}
            </button>
          </div>
        </div>
      )}
      {currentFeedback && feedback && (
        <div data-testid="urgent-call-feedback-saved" className="px-2 text-submeta text-ink-3">
          {t(currentFeedback === "worth_it" ? "assistant-urgentcall.feedback_saved_worth_it" : "assistant-urgentcall.feedback_saved_push_enough")}
          {tightened ? ` ${t("assistant-urgentcall.feedback_auto_tightened")}` : ""}
        </div>
      )}
    </div>
  );
  if (!callBack || open) return row;
  return (
    <div className="flex max-w-full items-center gap-1.5 self-start">
      {row}
      <Button
        tone="secondary"
        size="sm"
        icon="call"
        testId="urgent-call-back"
        onClick={() => {
          void api(`/assistant/calls/${encodeURIComponent(c.id)}/state`, { method: "POST", json: { state: "seen" } }).catch(() => {});
          requestVoiceCall(callBack, item.conversation);
        }}
        className="shrink-0 text-green"
      >
        {t("assistant-urgentcall.call_back")}
      </Button>
    </div>
  );
}
