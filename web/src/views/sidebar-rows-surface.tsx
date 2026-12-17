// The shared sidebar row surface the Agents views embed: the memoized session/navigation rows and the group-fill
// context. This ordinary module lives beside the sidebar family so it can compose the row host, while Agents pages
// consume the surface through `useSidebarRows` instead of importing the protected views/SidebarRows host directly.
// The default binding is the real implementation; tests that mock ./SidebarRows replace the same module.
import { createContext, useContext } from "react";
import { InGroupFill, NavRow, SessionRow, SubHeading } from "./SidebarRows";

export interface SidebarRowsSurface {
  SessionRow: typeof SessionRow;
  NavRow: typeof NavRow;
  SubHeading: typeof SubHeading;
  /** The row-style context LocalAgentsTab provides to switch cards vs rows. */
  InGroupFill: typeof InGroupFill;
}

const DEFAULT_SIDEBAR_ROWS: SidebarRowsSurface = { SessionRow, NavRow, SubHeading, InGroupFill };

const SidebarRowsContext = createContext<SidebarRowsSurface>(DEFAULT_SIDEBAR_ROWS);

export function SidebarRowsProvider({ value, children }: { value?: Partial<SidebarRowsSurface>; children: React.ReactNode }) {
  return <SidebarRowsContext.Provider value={{ ...DEFAULT_SIDEBAR_ROWS, ...value }}>{children}</SidebarRowsContext.Provider>;
}

export function useSidebarRows(): SidebarRowsSurface {
  return useContext(SidebarRowsContext);
}
