// The chat slots (core/module-host.ts ChatSlotComponents, docs/web/web.md "Modules"): where the chat page, the composer
// and the pending cards draw what enabled modules' code fills. A module that names a slot has its code loaded when a
// page first reaches the slot; until it is in, and for a module that is off, the slot draws nothing, so with no module
// filling a slot every screen is as it was. A module's part that throws is left out, never the page.
import { callPlacement } from "../lib/ui-placements-call";
import { SlotBoundary } from "./SlotBoundary";
import { useCallback, useSyncExternalStore, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { hasVoiceRequest, onVoiceRequest } from "../lib/voice-request";
import { useModuleSlot, useLoadedParts } from "./module-contributions";
import type { Interaction } from "../lib/types";
import { chatSlotFillers, type ChatBarPlace, type ChatPageProps, type ChatSlot, type ChatSlotComponents, type ComposerAction, type StarterPageProps } from "./module-host";

/** The enabled modules' components for a slot, each once its code is in; asks for the code of those not in yet. */
function useChatSlot<S extends ChatSlot>(slot: S, requested = false) {
  const fillers = useModuleSlot(slot, callPlacement, chatSlotFillers<S>, true, requested);
  return useLoadedParts<NonNullable<ChatSlotComponents[S]>>(fillers);
}

function renderFillers<C>(fillers: { id: string; Component: C }[], draw: (Part: C, id: string) => ReactNode) {
  return fillers.map(({ id, Component }) => <SlotBoundary key={id} id={id}>{draw(Component, id)}</SlotBoundary>);
}

/** `chat.tail`: what the modules draw at the end of the thread. */
export function ChatTail(props: ChatPageProps) {
  return <>{renderFillers(useChatSlot("chat.tail"), (Part) => <Part {...props} />)}</>;
}

/** `interaction.asked`: the modules' marks in a pending card's kicker row. */
export function InteractionMarks({ interaction }: { interaction: Interaction }) {
  return <>{renderFillers(useChatSlot("interaction.asked"), (Part) => <Part interaction={interaction} />)}</>;
}

/** A per-module callback that keeps one value for each module, stable across renders. */
function useReports<T>(): { values: Record<string, T | undefined>; reportFor: (id: string) => (value: T | undefined) => void } {
  const [values, setValues] = useState<Record<string, T | undefined>>({});
  const fns = useRef(new Map<string, (value: T | undefined) => void>());
  const reportFor = useCallback((id: string) => {
    let fn = fns.current.get(id);
    if (!fn) {
      fn = (value) => setValues((v) => (v[id] === value ? v : { ...v, [id]: value }));
      fns.current.set(id, fn);
    }
    return fn;
  }, []);
  return { values, reportFor };
}

/** `composer.trailingAction` (or the new-conversation page's `starter.trailingAction`, with its own props): the modules'
 *  parts for this page (`slot`, drawn anywhere in it), and the action the composer draws, the first module's that offers one. */
export function useComposerAction(page: ChatPageProps): { action: ComposerAction | undefined; slot: ReactNode };
export function useComposerAction(page: StarterPageProps, from: "starter.trailingAction"): { action: ComposerAction | undefined; slot: ReactNode };
export function useComposerAction(page: ChatPageProps | StarterPageProps, from: "composer.trailingAction" | "starter.trailingAction" = "composer.trailingAction") {
  // An answered call can arrive before the page opens. Take that request even if Start is hidden.
  const requested = useSyncExternalStore(onVoiceRequest, () => "sid" in page && hasVoiceRequest(page.mid, page.sid), () => false);
  const fillers = useChatSlot(from, requested) as ReturnType<typeof useChatSlot<"composer.trailingAction">>;
  const { values, reportFor } = useReports<ComposerAction>();
  const action = fillers.map((f) => f.visible ? values[f.id] : undefined).find((a) => a?.placementId === callPlacement.id);
  const slot = renderFillers(fillers, (Part, id) => <Part {...(page as ChatPageProps)} offer={reportFor(id)} />);
  return { action, slot };
}

/** `chat.bar`: the modules' bars for each place, and whether one takes the composer's place now. */
export function useChatBar(page: ChatPageProps): { taken: boolean; bar: (place: ChatBarPlace) => ReactNode } {
  const fillers = useChatSlot("chat.bar");
  const { values, reportFor } = useReports<boolean>();
  const taken = fillers.some((f) => values[`${f.id}/dock`] || values[`${f.id}/composer`]);
  const bar = (place: ChatBarPlace) =>
    renderFillers(fillers, (Part, id) => (
      <TakeReporter report={reportFor(`${id}/${place}`)}>{(take) => <Part {...page} place={place} take={take} />}</TakeReporter>
    ));
  return { taken, bar };
}

/** Hands a bar its `take`, and gives the place back when the bar goes (its module switched off, the page left). The
 *  bar says it in a layout effect, so the composer gives its place before the frame is painted. */
function TakeReporter({ report, children }: { report: (taken: boolean | undefined) => void; children: (take: (taken: boolean) => void) => ReactNode }) {
  useLayoutEffect(() => () => report(undefined), [report]);
  return <>{children(report)}</>;
}

export { ChatStageContext, type ChatStageHost } from "../ui/chat-stage";
