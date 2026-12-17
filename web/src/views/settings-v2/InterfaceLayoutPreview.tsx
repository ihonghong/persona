// Side-effect-free 1:1 Persona visual preview canvas container for InterfaceLayoutPage (#28869 Phase 10-5).
// Orchestrates Desktop/Phone shells, Sidebar preview, and scene-scoped lazy preview chunks so non-active
// business scenes stay out of both the first screen and the initial settings chunk.
import { Suspense } from "react";
import { lazyPage } from "../../lib/lazy-page";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { cx } from "../../ui/atoms";
import { getPhoneTabBarView } from "../../ui/phone-preview";
import type { PageArrangement } from "../SidebarPageList";
import type { WorkbenchScene } from "./interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "./interface-layout-model";
import { PreviewSidebar } from "./layout-workbench/preview/PreviewSidebar";
import {
  DESKTOP_BASE_H,
  DESKTOP_BASE_W,
  FILE_SIDEPANEL_W,
  PHONE_BASE_H,
  PHONE_BASE_W,
  PreviewZone,
  RAIL_W,
  SIDEBAR_W,
  navPagePlacementId,
  parseNavPagePlacementId,
} from "./layout-workbench/preview/previewShared";

export {
  DESKTOP_BASE_H,
  DESKTOP_BASE_W,
  PHONE_BASE_H,
  PHONE_BASE_W,
  navPagePlacementId,
  parseNavPagePlacementId,
};

const ChatScene = lazyPage(() => import("./layout-workbench/preview/scenes/ChatScene").then((m) => m.ChatScene));
const FilesScene = lazyPage(() => import("./layout-workbench/preview/scenes/FilesScene").then((m) => m.FilesScene));
const TerminalScene = lazyPage(() =>
  import("./layout-workbench/preview/scenes/TerminalScene").then((m) => m.TerminalScene),
);
const InboxScene = lazyPage(() => import("./layout-workbench/preview/scenes/InboxScene").then((m) => m.InboxScene));
const OverviewScene = lazyPage(() =>
  import("./layout-workbench/preview/scenes/OverviewScene").then((m) => m.OverviewScene),
);
const TasksScene = lazyPage(() => import("./layout-workbench/preview/scenes/TasksScene").then((m) => m.TasksScene));
const AgentsScene = lazyPage(() => import("./layout-workbench/preview/scenes/AgentsScene").then((m) => m.AgentsScene));
const MessagesScene = lazyPage(() =>
  import("./layout-workbench/preview/scenes/MessagesScene").then((m) => m.MessagesScene),
);
const SchedulesScene = lazyPage(() =>
  import("./layout-workbench/preview/scenes/SchedulesScene").then((m) => m.SchedulesScene),
);
const DevicesScene = lazyPage(() =>
  import("./layout-workbench/preview/scenes/DevicesScene").then((m) => m.DevicesScene),
);
const SpacesScene = lazyPage(() =>
  import("./layout-workbench/preview/scenes/SpacesScene").then((m) => m.SpacesScene),
);
const WebDocumentPreviewScene = lazyPage(() =>
  import("./layout-workbench/preview/scenes/WebDocumentPreviewScene").then((m) => m.WebDocumentPreviewScene),
);
const PreviewSidebarOverlays = lazyPage(() =>
  import("./layout-workbench/preview/PreviewSidebarOverlays").then((m) => m.PreviewSidebarOverlays),
);

const SIDEBAR_OVERLAY_REGIONS = new Set([
  "core/navigation.sidebar-hover-card",
  "core/usage.popover",
  "core/navigation.sidebar-conversation-menu",
]);

export interface InterfaceLayoutPreviewProps {
  assistantName: string;
  formFactor: UIPlacementFormFactor;
  scene: WorkbenchScene;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  navArrangement: PageArrangement;
  activeRegionId: string;
  focusedItemId: string | null;
  showHidden: boolean;
  /** Currently pinned assistant-private Saved Prompts for the composer shortcut strip preview (empty by default). */
  pinnedSavedPrompts?: readonly { id: string; name: string }[];
  onSelectZone: (regionId: string, anchor: HTMLElement | null) => void;
  onSelectItem: (regionId: string, itemId: string, anchor: HTMLElement | null) => void;
}

export function InterfaceLayoutPreview({
  assistantName,
  formFactor,
  scene,
  regionsById,
  navArrangement,
  activeRegionId,
  focusedItemId,
  showHidden,
  pinnedSavedPrompts,
  onSelectZone,
  onSelectItem,
}: InterfaceLayoutPreviewProps) {
  const PhoneTabBarView = getPhoneTabBarView();
  const sidebarHeaderRegion = regionsById.get("core/navigation.sidebar-header")!;
  const phoneTabsRegion = regionsById.get("core/navigation.mobile-tab-bar")!;
  const sidebarAsRail = sidebarHeaderRegion.variant === "rail";
  const sidebarWidth = sidebarAsRail ? RAIL_W : SIDEBAR_W;

  // Logical width before CSS scale(): identical at 54% zoom and 100% zoom so header folding never drifts.
  const chatLogicalWidth =
    formFactor === "compact"
      ? PHONE_BASE_W
      : scene === "files"
        ? DESKTOP_BASE_W - sidebarWidth - FILE_SIDEPANEL_W
        : DESKTOP_BASE_W - sidebarWidth;

  const sceneCommonProps = {
    formFactor,
    regionsById,
    activeRegionId,
    focusedItemId,
    showHidden,
    onSelectZone,
    onSelectItem,
  };

  const sceneFallback = <div className="uil-real-main-col" aria-busy="true" />;

  // Desktop Files mirrors real Persona 3-column coexistence: [ Sidebar | Chat | Right FileView SidePanel ].
  const mainScene =
    scene === "files" ? (
      formFactor === "regular" ? (
        <>
          <Suspense fallback={sceneFallback}>
            <ChatScene
              {...sceneCommonProps}
              chatLogicalWidth={chatLogicalWidth}
              pinnedSavedPrompts={pinnedSavedPrompts}
            />
          </Suspense>
          <aside className="uil-real-sidepanel" data-side-panel="" data-testid="uil-real-file-sidepanel">
            <Suspense fallback={sceneFallback}>
              <FilesScene {...sceneCommonProps} />
            </Suspense>
          </aside>
        </>
      ) : (
        <div className="uil-real-phone-file">
          <Suspense fallback={sceneFallback}>
            <FilesScene {...sceneCommonProps} />
          </Suspense>
        </div>
      )
    ) : scene === "terminal" ? (
      <Suspense fallback={sceneFallback}>
        <TerminalScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "inbox" ? (
      <Suspense fallback={sceneFallback}>
        <InboxScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "overview" ? (
      <Suspense fallback={sceneFallback}>
        <OverviewScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "tasks" ? (
      <Suspense fallback={sceneFallback}>
        <TasksScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "agents" ? (
      <Suspense fallback={sceneFallback}>
        <AgentsScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "messages" ? (
      <Suspense fallback={sceneFallback}>
        <MessagesScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "schedules" ? (
      <Suspense fallback={sceneFallback}>
        <SchedulesScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "devices" ? (
      <Suspense fallback={sceneFallback}>
        <DevicesScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "spaces" ? (
      <Suspense fallback={sceneFallback}>
        <SpacesScene {...sceneCommonProps} />
      </Suspense>
    ) : scene === "web_preview" ? (
      <Suspense fallback={sceneFallback}>
        <WebDocumentPreviewScene {...sceneCommonProps} />
      </Suspense>
    ) : (
      <Suspense fallback={sceneFallback}>
        <ChatScene
          {...sceneCommonProps}
          chatLogicalWidth={chatLogicalWidth}
          pinnedSavedPrompts={pinnedSavedPrompts}
        />
      </Suspense>
    );

  const sidebarOverlayEl =
    scene === "chat" && SIDEBAR_OVERLAY_REGIONS.has(activeRegionId) ? (
      <Suspense fallback={null}>
        <PreviewSidebarOverlays
          {...sceneCommonProps}
          sidebarAsRail={sidebarAsRail}
        />
      </Suspense>
    ) : null;

  if (formFactor === "regular") {
    return (
      <div className="uil-real-desktop-shell">
        <PreviewSidebar
          assistantName={assistantName}
          regionsById={regionsById}
          navArrangement={navArrangement}
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          showHidden={showHidden}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />
        {mainScene}
        {sidebarOverlayEl}
      </div>
    );
  }

  // Phone perspective: authentic 390×844 shell with real PhoneTabBarView.
  const showMessagesTab = phoneTabsRegion.items.some(
    (e) => e.item.id === "core/navigation.phone-messages" && e.visibility === "pinned",
  );
  const showExternalTab = phoneTabsRegion.items.some(
    (e) => e.item.id === "core/navigation.phone-external-chats" && e.visibility === "pinned",
  );

  return (
    <div className="uil-phone-frame">
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">{mainScene}</div>
      {sidebarOverlayEl}
      <PreviewZone
        regionId="core/navigation.mobile-tab-bar"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className={cx(phoneTabsRegion.variant === "icon-only" && "uil-phone-tabs-icon-only")}
      >
        <div
          onClick={(e) => {
            e.preventDefault();
            e.stopPropagation();
            const link = (e.target as HTMLElement | null)?.closest("a");
            if (!link) {
              onSelectZone("core/navigation.mobile-tab-bar", e.currentTarget);
              return;
            }
            const hrefVal = link.getAttribute("href") ?? "";
            const mappedId = hrefVal.includes("agent")
              ? "protected/phone.agents"
              : hrefVal.includes("messages")
                ? "core/navigation.phone-messages"
                : hrefVal.includes("external")
                  ? "core/navigation.phone-external-chats"
                  : hrefVal.includes("settings")
                    ? "protected/phone.settings"
                    : "protected/phone.assistant";
            onSelectItem("core/navigation.mobile-tab-bar", mappedId, link);
          }}
        >
          {PhoneTabBarView && (
            <Suspense fallback={null}>
              <PhoneTabBarView
                tab="assistant"
                waiting={2}
                showMessages={showMessagesTab}
                showExternal={showExternalTab}
                onNavigate={(e) => e.preventDefault()}
              />
            </Suspense>
          )}
        </div>
      </PreviewZone>
    </div>
  );
}
