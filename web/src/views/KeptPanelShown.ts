import { createContext, useContext } from "react";

// Standalone panels are always visible. A retained workspace panel can pause rendering without losing its connection.
export const KeptPanelShownContext = createContext(true);

export function useKeptPanelShown() {
  return useContext(KeptPanelShownContext);
}
