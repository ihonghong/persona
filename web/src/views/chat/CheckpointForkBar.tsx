// The minimal action bar at the top of a checkpoint fork candidate (Labs: workspace_checkpoint_rewind): adopt the
// candidate or discard it and remove its managed worktree (with a second confirmation). Loaded lazily only when the
// Labs switch is on, so a default install makes no request and adds no UI.
import { useEffect, useId, useMemo, useState } from "react";
import { t } from "../../i18n";
import { Button, Dialog, toast } from "../../ui/atoms";
import { DisclosureButton, DisclosurePanel } from "../../ui/Disclosure";
import { Icon } from "../../ui/icons";
import { NARROW_QUERY, useMedia } from "../../ui/overlay";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import {
  checkpointForkFailure,
  loadCheckpointFork,
  resolveCheckpointFork,
  type CheckpointFork,
} from "../../lib/checkpoint-fork";
import { navigate } from "../../lib/router";
import {
  CHECKPOINT_FORK_ADOPT,
  CHECKPOINT_FORK_DISCARD,
  projectCheckpointFork,
} from "./checkpoint-fork-placements";

export interface CheckpointForkBarProps {
  mid: string;
  sid: string;
}

function DetailRow({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  if (!value) return null;
  return (
    <div className="flex min-w-0 flex-col gap-0.5 sm:flex-row sm:gap-2">
      <dt className="shrink-0 text-ink-3">{label}</dt>
      <dd className={`min-w-0 text-ink-2 break-all select-text${mono ? " font-mono" : ""}`}>{value}</dd>
    </div>
  );
}

export function CheckpointForkBar({ mid, sid }: CheckpointForkBarProps) {
  const [fork, setFork] = useState<CheckpointFork | null | undefined>(undefined);
  const [busy, setBusy] = useState<"adopt" | "discard" | null>(null);
  const [error, setError] = useState("");
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const detailsId = useId();
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW_QUERY);
  const forkPlacement = useMemo(
    () => projectCheckpointFork(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );

  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setFork(undefined);
    setError("");
    void loadCheckpointFork(mid, sid, controller.signal)
      .then((response) => {
        if (active) setFork(response.fork ?? null);
      })
      .catch(() => {
        if (active) setFork(null);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [mid, sid]);

  if (!fork || fork.state !== "active") return null;

  const adoptFork = async () => {
    if (busy) return;
    setBusy("adopt");
    setError("");
    try {
      await resolveCheckpointFork(mid, sid, { action: "adopt" });
      setFork(null);
      toast(t("rewind.fork_adopted"), "ok");
    } catch (e) {
      setError(checkpointForkFailure(e));
    } finally {
      setBusy(null);
    }
  };

  const requestDiscard = () => {
    setError("");
    setConfirmOpen(true);
  };

  const close = () => {
    if (!busy) setConfirmOpen(false);
  };

  // Final, explicitly confirmed discard inside the second-step dialog.
  const confirm = async () => {
    if (busy) return;
    setBusy("discard");
    setError("");
    try {
      await resolveCheckpointFork(mid, sid, { action: "discard" });
      const source = fork.source_session_id;
      setConfirmOpen(false);
      setFork(null);
      toast(t("rewind.fork_discarded"), "ok");
      if (source) navigate({ name: "session", mid, sid: source });
    } catch (e) {
      setError(checkpointForkFailure(e));
    } finally {
      setBusy(null);
    }
  };

  const toggleExpanded = () => setDetailsOpen((open) => !open);

  const model = [fork.model, fork.effort].filter(Boolean).join(" · ");
  return (
    <>
      <div data-checkpoint-fork-bar className="shrink-0 border-b border-line bg-inset px-3 py-2 sm:px-4">
        <div className="mx-auto flex max-w-(--chat-stream-max) flex-wrap items-start gap-2.5 sm:flex-nowrap">
          <span className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full bg-surface text-accent-ink shadow-hairline">
            <Icon name="fork" size={14} stroke={2} />
          </span>
          <div className="min-w-0 flex-1">
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
              <span className="text-meta font-semibold text-ink">{t("rewind.fork_candidate_title", { turn: fork.source_turn })}</span>
              {fork.branch && <span className="text-submeta text-ink-3 break-all">{fork.branch}</span>}
            </div>
            <div className="mt-1 flex min-w-0 flex-col">
              <DisclosureButton open={detailsOpen} onToggle={toggleExpanded} controls={detailsId} className="self-start" />
              <DisclosurePanel open={detailsOpen} id={detailsId}>
                <dl className="flex flex-col gap-1 text-submeta">
                  <DetailRow label={t("rewind.fork_detail_worktree")} value={fork.worktree_path} mono />
                  <DetailRow label={t("rewind.fork_detail_branch")} value={fork.branch} mono />
                  <DetailRow label={t("rewind.fork_detail_source")} value={fork.source_session_id} mono />
                  <DetailRow label={t("rewind.fork_detail_role")} value={fork.role ?? ""} />
                  <DetailRow label={t("rewind.fork_detail_model")} value={model} />
                </dl>
              </DisclosurePanel>
            </div>
            {error && !confirmOpen && <p role="alert" className="mt-1 text-label break-words text-red">{error}</p>}
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-1.5 max-sm:w-full max-sm:justify-end">
            {forkPlacement.showAdopt && (
              <Button tone="primary" size="sm" busy={busy === "adopt"} disabled={busy !== null}
                data-ui-placement={CHECKPOINT_FORK_ADOPT} onClick={() => void adoptFork()}>
                {t("rewind.fork_adopt")}
              </Button>
            )}
            {forkPlacement.showDiscard && (
              <Button tone="danger" size="sm" busy={busy === "discard"} disabled={busy !== null}
                data-ui-placement={CHECKPOINT_FORK_DISCARD} onClick={requestDiscard}>
                {t("rewind.fork_discard")}
              </Button>
            )}
          </div>
        </div>
      </div>
      <Dialog
        open={confirmOpen}
        onClose={close}
        title={t("rewind.fork_discard_confirm_title")}
        footer={
          <>
            {/* keeps the candidate and closes the discard confirmation */}
            <Button tone="quiet" disabled={busy !== null} onClick={close}>{t("common.cancel")}</Button>
            {/* stops the candidate session and removes its managed worktree */}
            <Button tone="danger" busy={busy === "discard"} disabled={busy !== null} onClick={() => void confirm()}>
              {t("rewind.fork_discard_confirm_action")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-2">
          <p className="text-meta leading-relaxed text-ink-2">{t("rewind.fork_discard_confirm_body", { path: fork.worktree_path })}</p>
          {error && <p role="alert" className="text-label break-words text-red">{error}</p>}
        </div>
      </Dialog>
    </>
  );
}
