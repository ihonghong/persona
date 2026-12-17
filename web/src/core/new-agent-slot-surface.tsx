// The stable New Agent slot surface the New Agent sheet consumes. ./NewAgentSlots owns module loading and the merged
// launch patch; the sheet reads it through this injectable surface instead of importing the *Slots host directly.
import { createContext, useContext } from "react";
import { useNewAgentSlots } from "./NewAgentSlots";

export interface NewAgentSlotSurface {
  useNewAgentSlots: typeof useNewAgentSlots;
}

const DEFAULT_NEW_AGENT_SLOTS: NewAgentSlotSurface = { useNewAgentSlots };

const NewAgentSlotContext = createContext<NewAgentSlotSurface>(DEFAULT_NEW_AGENT_SLOTS);

export function NewAgentSlotSurfaceProvider({ value, children }: { value?: Partial<NewAgentSlotSurface>; children: React.ReactNode }) {
  return <NewAgentSlotContext.Provider value={{ ...DEFAULT_NEW_AGENT_SLOTS, ...value }}>{children}</NewAgentSlotContext.Provider>;
}

export function useNewAgentSlotSurface(): NewAgentSlotSurface {
  return useContext(NewAgentSlotContext);
}
