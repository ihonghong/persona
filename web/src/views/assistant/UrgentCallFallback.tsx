// Walkie-talkie fallback card shown when an answered outbound call cannot enter realtime
// duplex voice within 2 seconds: reads the opening line aloud when browser speech synthesis
// is available, lets the owner send a quick reply into the conversation, and reports call end.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import { Icon } from "../../ui/icons";
import type { IncomingCallView } from "./IncomingCall";

export function UrgentCallFallback({ call, onDone }: { call: IncomingCallView; onDone: () => void }) {
  const [reply, setReply] = useState("");
  const [lines, setLines] = useState<{ who: "persona" | "owner"; text: string }[]>(() => {
    const opener = call.context_packet?.opening_line || call.happening || call.body || call.title;
    return opener ? [{ who: "persona", text: opener }] : [];
  });
  const [sending, setSending] = useState(false);
  const startedAt = useRef(Date.now());

  useEffect(() => {
    const opener = call.context_packet?.opening_line || call.happening || call.body || call.title;
    if (!opener || typeof window === "undefined" || !("speechSynthesis" in window)) return;
    try {
      const utter = new SpeechSynthesisUtterance(opener);
      window.speechSynthesis.cancel();
      window.speechSynthesis.speak(utter);
    } catch {
      // Speech synthesis is optional; text stays visible in the fallback card.
    }
    return () => {
      try {
        window.speechSynthesis?.cancel();
      } catch {
        // Ignore cleanup errors in non-browser test environments.
      }
    };
  }, [call]);

  const sendMessage = async () => {
    const text = reply.trim();
    if (!text || sending) return;
    setSending(true);
    try {
      if (call.machine_id && call.conversation_id) {
        await api(`/machines/${encodeURIComponent(call.machine_id)}/sessions/${encodeURIComponent(call.conversation_id)}/send`, {
          method: "POST",
          json: { text },
        });
      }
      setLines((prev) => [...prev, { who: "owner", text }]);
      setReply("");
    } catch {
      // Keep draft so the owner can retry.
    } finally {
      setSending(false);
    }
  };

  const close = async () => {
    const seconds = Math.max(1, Math.round((Date.now() - startedAt.current) / 1000));
    const transcript = lines.map((l) => `${l.who === "persona" ? "Persona" : "You"}: ${l.text}`).join("\n");
    const lastOwner = [...lines].reverse().find((l) => l.who === "owner")?.text ?? "";
    try {
      await api(`/assistant/calls/${encodeURIComponent(call.id)}/state`, {
        method: "POST",
        json: { state: "ended", seconds, outcome: lastOwner, transcript },
      });
    } catch {
      // Best-effort end report.
    }
    onDone();
  };

  return (
    <div
      role="dialog"
      aria-label={call.title}
      data-testid="urgent-call-walkie-talkie"
      className="fixed inset-x-3 top-3 z-50 mx-auto flex max-w-sm flex-col gap-3 rounded-2xl bg-surface p-3.5 shadow-overlay"
    >
      <div className="flex min-w-0 items-center gap-2.5">
        <span className="flex size-9 shrink-0 items-center justify-center rounded-full bg-ai text-surface">
          <Icon name="call" size={16} stroke={2} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-card-title font-semibold text-ink">{call.title}</div>
          <div className="text-submeta text-ink-3">{t("assistant-urgentcall.fallback_badge")}</div>
        </div>
      </div>

      <div className="flex max-h-40 flex-col gap-1.5 overflow-y-auto rounded-card bg-field p-2.5 text-meta text-ink">
        {lines.map((line, i) => (
          <div key={i} className={line.who === "owner" ? "text-right text-ink-2" : "text-left text-ink"}>
            {line.text}
          </div>
        ))}
      </div>

      <div className="flex gap-2">
        <input
          type="text"
          value={reply}
          onChange={(e) => setReply(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") void sendMessage();
          }}
          placeholder={t("assistant-urgentcall.fallback_reply_placeholder")}
          aria-label={t("assistant-urgentcall.fallback_reply_placeholder")}
          data-testid="walkie-talkie-input"
          className="min-w-0 flex-1 rounded-control bg-field px-2.5 py-1.5 text-meta text-ink outline-none"
        />
        <button
          type="button"
          disabled={sending || !reply.trim()}
          data-testid="walkie-talkie-send"
          onClick={() => void sendMessage()}
          className="flex h-8 shrink-0 items-center justify-center rounded-control bg-field px-3 text-meta font-medium text-ink disabled:opacity-50"
        >
          {t("assistant-urgentcall.fallback_send")}
        </button>
      </div>

      <button
        type="button"
        data-testid="walkie-talkie-hangup"
        onClick={() => void close()}
        className="flex h-9 w-full items-center justify-center gap-1.5 rounded-control bg-field text-meta font-medium text-red"
      >
        <Icon name="hangUp" size={15} stroke={2} />
        {t("assistant-urgentcall.fallback_hangup")}
      </button>
    </div>
  );
}
