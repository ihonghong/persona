// The stable chat surface business pages and modules embed: the conversation view, the composer and the header
// contribution/action primitives. This is an ordinary chat helper (not a protected shell host), so pages outside
// views/chat consume the surface through `useChatSurface` instead of importing the heavy hosts directly. The default
// binding is the real implementation; tests that mock ./ChatView or ./Composer replace the same module the binding
// reads, and a provider may override the surface for a standalone composition.
import { createContext, useContext } from "react";
import { ChatHeaderActions, ChatHeaderContribution } from "./ChatHeaderActions";
import { ChatView } from "./ChatView";
import { Composer } from "./Composer";

export interface ChatSurface {
  ChatView: typeof ChatView;
  Composer: typeof Composer;
  ChatHeaderActions: typeof ChatHeaderActions;
  /** The identity wrapper ChatView recognizes by exact component reference; always the shell's own. */
  ChatHeaderContribution: typeof ChatHeaderContribution;
}

const DEFAULT_CHAT_SURFACE: ChatSurface = {
  ChatView,
  Composer,
  ChatHeaderActions,
  ChatHeaderContribution,
};

const ChatSurfaceContext = createContext<ChatSurface>(DEFAULT_CHAT_SURFACE);

export function ChatSurfaceProvider({ value, children }: { value?: Partial<ChatSurface>; children: React.ReactNode }) {
  return <ChatSurfaceContext.Provider value={{ ...DEFAULT_CHAT_SURFACE, ...value }}>{children}</ChatSurfaceContext.Provider>;
}

export function useChatSurface(): ChatSurface {
  return useContext(ChatSurfaceContext);
}
