// A stopped Agent's chat (#4754, docs/web/web.md "Terminal ⇄ chat"): it keeps its conversation and its terminal and takes
// no messages, so the composer's place holds one read-only line with the two ways on: its Terminal, and Resume (which
// opens the terminal too, where the resumed Agent shows up). Resume's progress and error are shared with the terminal's
// own Resume (lib/agent-resume.ts).
import { useContext, type ReactNode } from "react";
import { ComposerLayout } from "./composer-layout/host";
import { t } from "../../i18n";
import { resumeInTerminal, useResume } from "../../lib/agent-resume";
import { stoppedClaudeModes } from "../../lib/model-switch";
import type { Session } from "../../lib/types";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { AgentModelPill } from "./ModelPill";
import { PermissionPicker } from "./PermissionPicker";

// Next-start options keep their fixed order. Neither owns Terminal or Resume.
function StoppedModes({ permission, model }: { permission: ReactNode; model: ReactNode }) {
  const visibility = useContext(ComposerLayout)?.visibility;
  const showPermission = visibility?.["core/composer.permission-mode"] !== "hidden";
  const showModel = visibility?.["core/composer.model"] !== "hidden";
  if (!showPermission && !showModel) return null;
  return (
    <span className="flex min-w-0 max-w-full flex-wrap items-center gap-1" data-stopped-modes>
      {showPermission && permission}
      {showModel && model}
    </span>
  );
}

export function StoppedAgentLine({ mid, sid, onTerminal, reason, session }: { mid: string; sid: string; onTerminal: () => void; reason?: string; session?: Session }) {
  const resume = useResume(mid, sid);
  const canConfigure = Boolean(session && stoppedClaudeModes(session));
  return (
    <div role="status" data-stopped-agent className="flex flex-wrap items-center gap-x-2 gap-y-1.5 rounded-card bg-inset px-3 py-2 text-xs text-ink-2">
      <Icon name="stop" size={13} className="shrink-0 text-ink-3" />
      <span className="min-w-0 flex-1 basis-48 break-words">{reason || t("chat-chatview.stopped_line")}</span>
      {canConfigure && session && (
        <StoppedModes permission={<PermissionPicker session={session} />} model={<AgentModelPill session={session} />} />
      )}
      <span className="flex shrink-0 items-center gap-1.5">
        <Button tone="quiet" icon="terminal" onClick={onTerminal}>{t("lib-terminals.terminal")}</Button>
        <Button
          tone="secondary"
          icon="play"
          busy={resume.phase === "resuming"}
          onClick={() => void resumeInTerminal(mid, sid, onTerminal)}
        >
          {t("chat-closed.resume")}
        </Button>
      </span>
      {resume.phase === "failed" && <p role="alert" className="w-full break-words text-red">{t("chat-closed.resume_failed", { error: resume.error })}</p>}
    </div>
  );
}

export default StoppedAgentLine;
