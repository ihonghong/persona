// The live talking-head avatar of a call (docs/assistant/voice.md 5.13, docs/design/DESIGN_SYSTEM.md "Live talking-head
// avatar in web voice calls"), laid out by the picture's real shape (the size `ready.avatar.video` said, then the decoded
// frame's, else a square) in the display mode chosen on this device (avatar-view.ts, ../avatar-layout.ts):
// - Full screen: over the whole call area (ChatView's cover layer), the picture filling it where that cuts little off,
//   else whole with its own edge colour on its sides; the call's bar floats over its foot and never hides.
// - Side by side: a portrait column beside the conversation on a wide page (30-40% of its width, its full height); a
//   banner over the conversation on a narrow one, the portrait cut from its top to its face and shoulders. A narrow
//   page's Full screen turns to that banner while a card needs an answer or the keyboard is up, and back after.
// - Voice only: one quiet row (Avatar · status · Show avatar); the video is off (`avatar_view{on:false}`).
// In each place the decoded H.264 canvas cross-fades in place over the avatar's poster (same shape and framing), or,
// without one, over the decorative VoiceOrb: nothing moves as video comes and goes. While the voice speaks the picture
// is the Interrupt button, as on the iPhone. Closes `/avatar/ws` and sends `avatar_view{on:false}` whenever Voice only,
// page-hidden, tab-switched, or with reduced motion; under reduced motion the stage shows only the still poster, and
// without one it is not shown.
import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { useChatStageHost } from "../../../ui/chat-stage";
import { t } from "../../../i18n";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { avatarAspect, bannerPicture, defaultAvatarMode, fillPicture, sideColumnWidth, type PictureBox } from "../avatar-layout";
import type { OrbPhase } from "../bar-line";
import { useVoiceSnapshot } from "../calls";
import type { VoiceConversation, VoiceSnapshot } from "../conversation";
import { AvatarPicture, useElementSize } from "./AvatarPoster";
import { stageHosts, useAvatarView } from "./avatar-view";

function usePageVisible(): boolean {
  const [visible, setVisible] = useState(() =>
    typeof document === "undefined" ? true : document.visibilityState === "visible",
  );
  useEffect(() => {
    if (typeof document === "undefined") return;
    const onChange = () => setVisible(document.visibilityState === "visible");
    onChange();
    document.addEventListener("visibilitychange", onChange);
    return () => document.removeEventListener("visibilitychange", onChange);
  }, []);
  return visible;
}

/** A narrow page's banner: its height while the conversation has room, and while a card or the keyboard needs it. */
const BANNER = "h-[min(38dvh,340px)]";
const BANNER_COMPACT = "h-[min(132px,22dvh)]";
/** The banner's foot dissolves into the page (the picture is cut there, at the shoulders). */
const BANNER_FADE: CSSProperties = {
  maskImage: "linear-gradient(to bottom, black 72%, rgb(0 0 0 / 0.55) 86%, rgb(0 0 0 / 0.16) 95%, transparent)",
  WebkitMaskImage: "linear-gradient(to bottom, black 72%, rgb(0 0 0 / 0.55) 86%, rgb(0 0 0 / 0.16) 95%, transparent)",
};
/** The side column's inset from the conversation's edges (px), and its tile's corner. */
const SIDE_INSET = 12;

export function VoiceAvatarStage({ call, phase, statusText }: {
  call: VoiceConversation;
  phase: OrbPhase;
  statusText: string;
}) {
  const snap = useVoiceSnapshot(call);
  const stage = useChatStageHost();
  const { host, visible: chatVisible, syncScroll } = stage;
  const pageVisible = usePageVisible();
  const view = useAvatarView(call, snap);
  const [canvasEl, setCanvasEl] = useState<HTMLCanvasElement | null>(null);

  const { available, mode, narrow } = view;
  const place = view.place;
  const video = available && mode !== "voice";
  const stageVisible = video && Boolean(snap?.avatarEnabled) && chatVisible && pageVisible;

  useEffect(() => {
    const win = typeof window !== "undefined" ? window : null;
    call.setAvatarSurface("main", stageVisible, stageVisible ? canvasEl : null, stageVisible ? win : null);
  }, [call, stageVisible, canvasEl]);

  useEffect(() => () => {
    call.setAvatarSurface("main", false, null, null);
  }, [call]);

  // A banner growing or shrinking keeps a bottom-pinned transcript where it was, frame by frame.
  const compactBanner = place === "banner" && view.needsRoom;
  const firstBanner = useRef(true);
  useLayoutEffect(() => {
    if (place !== "banner") {
      firstBanner.current = true;
      return;
    }
    syncScroll?.();
    if (firstBanner.current || typeof requestAnimationFrame !== "function") {
      firstBanner.current = false;
      return;
    }
    const until = performance.now() + 260;
    let id = requestAnimationFrame(function step(now) {
      syncScroll?.();
      if (now < until) id = requestAnimationFrame(step);
    });
    return () => cancelAnimationFrame(id);
  }, [place, compactBanner, syncScroll]);

  if (!snap || !available) return null;

  if (place === "row") {
    const row = (
      <div data-testid="voice-avatar-collapsed" data-avatar-place="row" className="relative z-10 border-b border-line bg-surface">
        <div className="mx-auto flex w-full composing items-center justify-between gap-2 px-4 py-1.5 sm:px-7">
          <div className="flex min-w-0 items-center gap-2">
            <Icon name="videoOff" size={14} stroke={2} className="shrink-0 text-ink-3" />
            <span className="truncate text-label font-medium text-ink">{t("voice.avatar_label")}</span>
            <span className="truncate text-label text-ink-3">{statusText}</span>
          </div>
          <button
            type="button"
            data-testid="voice-avatar-expand"
            onClick={() => call.setAvatarMode(defaultAvatarMode(narrow))}
            className="touch-hit flex shrink-0 items-center gap-1 rounded-control px-2 py-1 text-label font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon name="video" size={13} stroke={2} />
            <span>{t("voice.avatar_toggle")}</span>
          </button>
        </div>
        <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-full h-6 bg-gradient-to-b from-page via-page/80 to-transparent" />
      </div>
    );
    return host ? createPortal(row, host) : row;
  }

  const picture = (fit: (w: number, h: number, aspect: number) => PictureBox, orb: string) => (
    <AvatarPicture call={call} snap={snap} phase={phase} posterURL={view.posterURL} fit={fit} orbClass={orb} canvasRef={setCanvasEl} testID="voice-avatar" />
  );
  const common = {
    "data-testid": "voice-avatar-stage",
    "data-avatar-place": place,
    "data-avatar-mode": mode,
    "data-avatar-showing": snap.avatarShowing ? "true" : "false",
    "data-avatar-state": snap.avatarState,
    "data-avatar-compact": compactBanner ? "true" : "false",
    "data-avatar-poster": snap.avatarPosterState,
  };

  const { side, cover } = stageHosts(stage);
  if (place === "cover" && cover) {
    return createPortal(
      <div {...common} className="absolute inset-0 bg-page transition-opacity duration-200 ease-out starting:opacity-0 motion-reduce:transition-none">
        {picture(fillPicture, "w-[44%] max-w-[220px]")}
        {/* the call's bar floats over the picture's foot: a soft shade under it keeps the picture's edge calm there */}
        <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 bottom-0 h-40 bg-gradient-to-t from-black/25 to-transparent dark:from-black/45" />
      </div>,
      cover,
    );
  }

  if (place === "side" && side) {
    return <SideColumn common={common} area={side.parentElement} snap={snap} into={side}>{picture(fillPicture, "w-[56%] max-w-[168px]")}</SideColumn>;
  }

  const banner = (
    <div {...common} className="relative z-10 bg-page">
      <div className={cx("relative w-full transition-[height] duration-200 ease-out motion-reduce:transition-none", compactBanner ? BANNER_COMPACT : BANNER)} style={BANNER_FADE}>
        {picture(bannerPicture, compactBanner ? "w-[30%] max-w-[96px]" : "w-[40%] max-w-[168px]")}
      </div>
      {/* Soft fade over the transcript's top padding so scrolled-up message bubbles never peek out as a hard bar. */}
      <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-full h-6 bg-gradient-to-b from-page via-page/80 to-transparent" />
    </div>
  );
  return host ? createPortal(banner, host) : banner;
}

/** Side by side on a wide page: a portrait tile in a column beside the conversation, as tall as it, as wide as the
 *  picture is at that height (30-40% of the call area). */
function SideColumn({ common, area, snap, into, children }: {
  common: Record<string, string>;
  area: Element | null;
  snap: VoiceSnapshot;
  into: HTMLElement;
  children: React.ReactNode;
}) {
  const size = useElementSize(area);
  const aspect = avatarAspect(snap.avatarFrameSize, snap.avatarVideoSize);
  const inner = sideColumnWidth(size.w, Math.max(0, size.h - 2 * SIDE_INSET), aspect);
  const width = inner > 0 ? inner + SIDE_INSET : undefined;
  return createPortal(
    <div
      {...common}
      className={cx("flex h-full shrink-0 py-3 pr-3 transition-[width,opacity] duration-200 ease-out starting:opacity-0 motion-reduce:transition-none", !width && "w-[36%]")}
      style={width ? { width } : undefined}
    >
      <div className="relative size-full overflow-clip rounded-card shadow-card">{children}</div>
    </div>,
    into,
  );
}
