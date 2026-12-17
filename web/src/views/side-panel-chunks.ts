import type { RootOverlay } from "./shell/root-overlays";
import { lazyPage } from "../lib/lazy-page";
import { registerSideQuestionPreloader } from "../lib/panel";

// The shell and its contents can load together before the first side question.
export const SidePanel: RootOverlay<"core/shell.side-panel"> = lazyPage(() => import("./SidePanel").then((m) => m.SidePanel));
export const SidesPanel = lazyPage(() => import("./chat/SideQuestionPanel").then((m) => m.SidesPanel));

// Let chat content warm both chunks through lib/panel without importing this protected chunk host. Register at module
// scope so any importer (including a unit test that spies on the chunks) has the binding.
registerSideQuestionPreloader(() => Promise.all([SidePanel.preload(), SidesPanel.preload()]));
