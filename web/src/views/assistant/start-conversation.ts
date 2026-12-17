// A new conversation's start from the new-conversation page (views/PersonaAssistant.tsx `Starter`): with its first
// message, or with none for a call (the voice module's `starter.trailingAction`, docs/assistant/voice.md 6.14), and what
// the page shows while a first message's start is on its way (StartPending.tsx). The page asks for this as it shows, and
// runs it once a start's local feedback is on screen: none of it is on the first screen.
import { startConversation, type StartRetry } from "../../lib/assistant-start";
import { NEW_CONVERSATION, pickedExecutionRoute, pickedEffort, pickedLauncher, pickedModel, pickedServiceTier, pickedStartMachine, pickEffort, pickLauncher, pickServiceTier, pickStartMachine } from "../../lib/assistant-chat";
import { ASSISTANT_START_SERVICE_TIER_FEATURE, canonicalLauncher, findAssistantLauncher } from "../../lib/assistant-models";
import { conversationPage } from "../../lib/conversation-page";
import { uuid } from "../../lib/format";
import { noteConversation, ownerHeaders, shownManager } from "../../lib/manager-choice";
import { noteSent } from "../../lib/outbox";
import { codedFailure, passesBySelf, type CodedFailure } from "../../lib/readiness";
import { navigate } from "../../lib/router";
import { assistantLaunchers } from "../../lib/session-models";
import { getState, hubHas, refreshAssistant } from "../../lib/store";
import { reportError } from "../../lib/error-hook";
import type { AssistantInfo, Session } from "../../lib/types";
import { t } from "../../i18n";
import type { Outgoing } from "../../lib/composer-outgoing";

export { StartPending } from "./StartPending";

// The wire request it sends (lib/assistant-start.ts loads it then): asked for now, so the first start waits for neither.
void import("../../lib/assistant-turn").catch(() => {});

export interface StarterStart {
  /** The first message; null for a call's start, which has none. */
  out: Outgoing | null;
  /** Turns false when the start is no longer wanted (the call was hung up): the page then stays where it is. */
  wanted: () => boolean;
  /** The page starts the main conversation. */
  main: boolean;
  /** The assistant the page showed at Send: a manager switched while the chunk loads does not change what it starts. */
  assistant: AssistantInfo | null;
  /** The page's in-doubt receipt for a first message (lib/assistant-turn.ts `startConversation`): a call's start keeps
   *  none, so it never takes over or clears a typed message's. */
  retry: StartRetry;
  /** The conversations started with a first message, until their transcript has it (the page's "Preparing"). */
  starting: Set<string>;
  /** The manager the page wrote it for (its `X-Persona-Manager`), and the one it showed, both read at Send. */
  chosen: string | undefined;
  from: string;
  /** Says why the start did not go (the page's failure card, and its readiness read again): only while it is wanted. */
  failed: (failure: CodedFailure | null) => void;
}

/** Starts the conversation and moves the page to it. Settles with it, or null when it did not start (`failed` was told
 *  why), the page moved to another manager meanwhile, or it is no longer wanted (checked before each attempt and once
 *  it started: what the hub started all the same is listed, and on the main page it is the main conversation now, which
 *  the page reads before this settles). Only a failure to start says so: once the conversation started, a slip in
 *  noting it or moving the page is reported, never shown as a failed start. */
export async function startFromStarter({ out, wanted, main, assistant, retry, starting, chosen, from, failed }: StarterStart): Promise<Session | null> {
  if (!wanted()) return null;
  // whether the hub takes a start's native speed (`assistant_start_service_tier`)
  const serviceTier = hubHas(getState().features, ASSISTANT_START_SERVICE_TIER_FEATURE);
  let request: { body: Record<string, unknown>; headers: ReturnType<typeof ownerHeaders>; launcher: string | undefined; route: boolean };
  try {
    // what the model pill picked for this new chat (#5033): launcher, model, effort and native speed stay independent
    const selected = pickedLauncher(NEW_CONVERSATION);
    const route = pickedExecutionRoute(NEW_CONVERSATION);
    const targetMachine = !main ? pickedStartMachine() : undefined;
    const { info } = assistantLaunchers(targetMachine || assistant?.machine_id || "");
    const offered = findAssistantLauncher(info, selected);
    if (selected && info && !offered && canonicalLauncher(selected) !== "claude") {
      failed({ code: "", error: t("chat-modelpill.draft_launcher_unavailable", { launcher: selected }) });
      return null;
    }
    const launcher = offered?.name ?? (selected && canonicalLauncher(selected));
    const machine_id = targetMachine && targetMachine !== assistant?.machine_id ? targetMachine : undefined;
    // written for the manager shown at Send (`chosen`): its retries go there even if the switcher moves meanwhile
    const body = { ...route, prompt: out?.text ?? "", images: out?.images.length ? out.images : undefined, launcher, model: launcher || route ? pickedModel(NEW_CONVERSATION) : undefined, effort: pickedEffort(NEW_CONVERSATION), service_tier: serviceTier && !chosen ? pickedServiceTier() : undefined, ...(machine_id ? { machine_id } : {}), main: main || undefined };
    request = { body, headers: ownerHeaders(chosen), launcher: launcher || undefined, route: Boolean(route) };
  } catch (e) {
    failed(codedFailure(e));
    return null;
  }
  // one op id for this message, its quiet retries included (#1382); sent again after a refusal, it gets a new one
  const opId = uuid();
  let started: Awaited<ReturnType<typeof startConversation>>;
  for (let attempt = 0; ; attempt++) {
    try {
      started = await startConversation(request.body, request.headers, opId, out ? retry : undefined);
      break;
    } catch (e) {
      // the assistant restarting: a few seconds, tried again without a word (docs/assistant/onboarding.md 4.6)
      if (passesBySelf(e) && attempt < 3) {
        await new Promise((done) => setTimeout(done, 2000));
        // the page moved to another manager meanwhile: this one's words stay in the box, nothing goes elsewhere; nor
        // does a call hung up meanwhile try again
        if (shownManager() !== from || !wanted()) return null;
        continue;
      }
      // a card, not a toast (4.4); the readiness changed with it, most likely
      failed(codedFailure(e));
      return null;
    }
  }
  const session = started.session;
  try {
    // its own requests (feed, stop…) go to the manager it started with, whatever the page shows later
    noteConversation(session.session_id, chosen);
    const read = refreshAssistant().catch(() => {});
    if (!wanted()) {
      // hung up meanwhile: the page stays. On the main page what the hub opened is the main conversation now: the page
      // knows that before it takes a first message again, which would otherwise start a second one to replace it. A read
      // that fails or times out leaves a narrow window: the box lets go before the page knows, and a message sent before
      // the hub's next push of the assistant would start a second main conversation.
      if (main) await read;
      return null;
    }
    if (out) {
      starting.add(session.session_id);
      // the prompt shows in the conversation at once (it started with it), until its transcript has it
      noteSent(session.machine_id, session.session_id, out);
    }
    if (request.launcher || request.route) pickLauncher(NEW_CONVERSATION, undefined);
    pickEffort(NEW_CONVERSATION, undefined);
    pickServiceTier(undefined);
    pickStartMachine(undefined);
    navigate(conversationPage(session.session_id, session.machine_id, from, undefined, Boolean(session.machine_id && session.machine_id !== assistant?.machine_id)));
  } catch (e) {
    reportError(e, "starter_start");
  }
  return session;
}
