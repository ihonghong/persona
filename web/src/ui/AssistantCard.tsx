// Thin first-screen shell for assistant cards (docs/assistant/assistant-views.md): keeps the exported constants,
// contexts and openTargetOf in place while deferring the card renderer (ui/AssistantCardBody.tsx) and its static
// dependencies (lib/assistant-view.ts, lib/assistant-html.ts, lib/assistant-views.ts, lib/extension-ui.ts) off the
// cold first screen. ViewBody and ExtensionChart use the idle preload below, while the card body itself loads on intent.
// Keeps the side-effect import of views/extensions/view-sections-lazy.tsx on the first screen so ViewBody and
// ExtensionChart stay registered for the idle preload (#3614) and Rollup keeps ExtensionChart out of the admin chunk
// with zero impact on IDLE_TIER_BUDGET.
import { createContext, Suspense } from "react";
import { openTarget, type OpenTarget } from "../lib/assistant-card-actions";
import { assistantCardSummary, cardTooLarge, type AssistantBlock } from "../lib/assistant-card-text";
import type { AssistantView } from "../lib/extension-wire";
import { openTask } from "../lib/handoff";
import { lazyPage } from "../lib/lazy-page";
import { openLink } from "../lib/links";
import { openPanel } from "../lib/panel";
import { navigate } from "../lib/router";
import "../views/extensions/view-sections-lazy";
import { t } from "../i18n";
import { toast } from "./atoms";

/** The fenced blocks drawn as cards. */
export const CARD_LANGUAGES = ["persona-view", "persona-card"];

/** The hub feature that says card answers, live cards and registered blocks are there (docs/assistant/assistant-views.md). */
export const VIEWS_FEATURE = "assistant_views";

/** The assistant conversation the cards drawn below belong to (none: an agent's chat, where nothing acts). */
export const CardConversation = createContext<string>("");
/** The text item a block is drawn from (none while it streams: drawn, nothing acts). */
export const CardItem = createContext<{ id: string; text: string } | null>(null);

/** Whether html components run here: matches WEB_HTML_RUNTIME_VERIFIED (dev pages and tests may set it for themselves). */
export const HtmlRuntime = createContext<boolean>(true);
/** Export / Share as Image mode: renders UI v14 live `View.model` state directly as static visuals without interactive chrome. */
export const CardExportMode = createContext<boolean>(false);

const AssistantCardBody = lazyPage(() => import("./AssistantCardBody").then((m) => m.AssistantCardBody));
const LiveCardBody = lazyPage(() => import("./AssistantCardBody").then((m) => m.LiveCardBody));

function CardSummary({ lang, code }: { lang: string; code: string }) {
  return <p className="whitespace-pre-wrap">{assistantCardSummary(lang, code) || t("ui-assistantcard.unavailable")}</p>;
}

export type AssistantCardProps = {
  lang: string;
  code: string;
  fallback: React.ReactNode;
  block?: AssistantBlock;
  preview?: boolean;
  /** A streaming repair closed this fence temporarily; its source is still unfinished. */
  pending?: boolean;
};

export function AssistantCard(props: AssistantCardProps) {
  if (props.preview && !cardTooLarge(props.code)) return props.fallback;
  return (
    <Suspense fallback={<CardSummary lang={props.lang} code={props.code} />}>
      <AssistantCardBody {...props} />
    </Suspense>
  );
}

/** A live card of the feed (kind view): the newest version the hub sent, drawn in place. `pinned`: the conversation's
 *  progress summary in the Summary entry's tray (#25535, views/assistant/AssistantTrayContents.tsx), whose header and
 *  status line say the title and the status, so the first page leaves them out, drawn in the pinned look
 *  (views/extensions/pinned-look.ts). */
export function LiveCard(props: { conversation: string; id: string; first?: AssistantView; pinned?: boolean }) {
  return (
    <Suspense fallback={null}>
      <LiveCardBody {...props} />
    </Suspense>
  );
}

/** Opens what an open action names, inside the app; a target the web does not open says so, never the system.
 *  `manager`: the chat's the card is in (openLink). */
export function openTargetOf(target: string, manager?: string) {
  const to: OpenTarget | undefined = openTarget(target);
  switch (to?.kind) {
    case "web":
      openLink(to.url, undefined, manager);
      return;
    case "session":
      navigate({ name: "session", mid: to.mid, sid: to.sid });
      return;
    case "task":
      openTask(to.id, manager);
      return;
    case "kb":
      navigate({ name: "kb", kind: to.path[0], id: to.path.slice(1).join("/") || undefined });
      return;
    case "file":
      openPanel({ kind: "file", mid: to.mid, path: to.path });
      return;
    case "terminal":
      navigate({ name: "machine", mid: to.mid, subview: "terminal" });
      return;
    case "ext-terminal":
      navigate({ name: "ext-terminal", extension: to.extension, target: to.target });
      return;
    default:
      toast(t("ui-assistantcard.cannot_open"), "error");
  }
}
