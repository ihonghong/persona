import { Fragment, Suspense, type ComponentProps, type ReactNode } from "react";
import type { ShellHost } from "../../core/ui-contracts";
import { lazyPage } from "../../lib/lazy-page";
import {
  MESSAGE_ANSWER_BODY, MESSAGE_PROCESS_BLOCKS_REGION, MESSAGE_THINKING_BLOCK, MESSAGE_WORK_STEPS,
  type MessageProcessBlockID, type ProjectedMessageProcessBlocks,
} from "./message-process-blocks-placements";

type StreamRegion = Extract<ShellHost, { role: "message-stream" }>["region"];

// Keep pictures and tool views before the words that describe them, even when work is hidden.
function renderProcessBlocks(
  projection: ProjectedMessageProcessBlocks, extras: ReactNode, render: (id: MessageProcessBlockID) => ReactNode,
) {
  return projection.order.map((id) => {
    if (id === MESSAGE_THINKING_BLOCK && projection.combineThinkingAndWork) return null;
    return (
      <Fragment key={id}>
        {id === MESSAGE_ANSWER_BODY && !projection.showWorkSteps && extras}
        {render(id)}
        {id === MESSAGE_WORK_STEPS && extras}
      </Fragment>
    );
  });
}

const PendingCards = lazyPage(() => import("./Interactions").then((m) => m.PendingCards));
export const preloadInteractiveCards = PendingCards.preload;

// This surface is protected. Its presence also decides whether the dock can show a task decision.
function renderInteractiveCards(props: ComponentProps<typeof PendingCards>) {
  if (!props.interactions.length && !props.answered.length && !props.delegated?.length) return null;
  return <Suspense fallback={null}><PendingCards {...props} /></Suspense>;
}

export const messageStream = {
  [MESSAGE_PROCESS_BLOCKS_REGION]: renderProcessBlocks,
  "core/conversation.interactive-cards": renderInteractiveCards,
} satisfies Record<StreamRegion, unknown>;
