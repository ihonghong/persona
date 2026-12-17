// The stable chat slot surface the conversation interactions consume. ./ChatSlots owns module contribution loading;
// Interactions reads the asked-card marks through this injectable surface instead of importing the *Slots host.
import { createContext, useContext } from "react";
import { InteractionMarks } from "./ChatSlots";

export interface ChatSlotSurface {
  InteractionMarks: typeof InteractionMarks;
}

const DEFAULT_CHAT_SLOTS: ChatSlotSurface = { InteractionMarks };

const ChatSlotContext = createContext<ChatSlotSurface>(DEFAULT_CHAT_SLOTS);

export function ChatSlotSurfaceProvider({ value, children }: { value?: Partial<ChatSlotSurface>; children: React.ReactNode }) {
  return <ChatSlotContext.Provider value={{ ...DEFAULT_CHAT_SLOTS, ...value }}>{children}</ChatSlotContext.Provider>;
}

export function useChatSlotSurface(): ChatSlotSurface {
  return useContext(ChatSlotContext);
}
