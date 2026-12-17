// Settings › Labs reversible entry for the Feishu bot's auto-join rules for meetings (#34154).
// Directly reads and patches the canonical `module/lark/meeting-auto-join` UI placement under
// `core/settings.meeting-auto-join` (hidden by default), so the switch and the rules' settings share one source of truth:
// nothing else stores whether they show. Hiding them never turns a rule off.
import { t } from "../../i18n";
import {
  MEETING_AUTO_JOIN,
  MEETING_AUTO_JOIN_REGION,
  projectMeetingAutoJoin,
} from "./integrations/meeting-auto-join-placements";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "../../lib/configuration/contract";
import {
  patchPublicUIPlacements,
  publicPlacementsReadOnly,
  publicPlacementsSnapshot,
  subscribePublicUIPlacements,
  type PublicPlacements,
} from "../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../lib/ui-placements-edits";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { uIPlacementID, uIPlacementRegionID, type UIPlacementScope } from "../../lib/ui-placements-wire";
import { PHONE } from "../../lib/viewport";

export const MEETING_AUTO_JOIN_LABS_ID = "meeting-auto-join";
const FIELD = "enabled";

function currentFormFactor(): UIPlacementFormFactor {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return "regular";
  return window.matchMedia(PHONE).matches ? "compact" : "regular";
}

function hasLiveEntry(snapshot: PublicPlacements, scope: UIPlacementScope): boolean {
  const bucket = effectiveUIPlacements(snapshot, scope).find((item) => item.region_id === MEETING_AUTO_JOIN_REGION);
  return Boolean(bucket?.entries?.some((entry) => entry.id === MEETING_AUTO_JOIN && entry.binding?.hosts.includes("web")));
}

function isPlacementSupported(snapshot: PublicPlacements | undefined, scope: UIPlacementScope): boolean {
  if (!snapshot) return false;
  if (hasLiveEntry(snapshot, scope)) return true;
  const layers = new Set(scopeLayers(scope));
  return snapshot.recommendation.baseline.some(
    (bucket) =>
      bucket.region_id === MEETING_AUTO_JOIN_REGION &&
      layers.has(bucket.scope) &&
      bucket.entries?.some((entry) => entry.id === MEETING_AUTO_JOIN && entry.binding?.hosts.includes("web")),
  );
}

function revisionOf(layoutRevision: string, scope: UIPlacementScope, enabled: boolean, writable: boolean): string {
  return `${layoutRevision}:${scope}:${enabled ? "1" : "0"}:${writable ? "rw" : "ro"}`;
}

function renderDocument(opts: {
  enabled: boolean;
  revision: string;
  writable: boolean;
  disabledReason?: string;
}): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: MEETING_AUTO_JOIN_LABS_ID,
    revision: opts.revision,
    title: t("settings-labs.meeting_auto_join_area"),
    groups: [{
      id: MEETING_AUTO_JOIN_LABS_ID,
      title: t("settings-labs.trial"),
      fields: [{
        id: FIELD,
        kind: "toggle",
        default: false,
        title: t("settings-labs.meeting_auto_join_title"),
        description: t("settings-labs.meeting_auto_join_hint"),
        ...(!opts.writable && { read_only: true, disabled_reason: opts.disabledReason }),
        details: [
          { title: t("settings-labs.scope"), description: t("settings-labs.meeting_auto_join_scope") },
          { title: t("settings-labs.activation"), description: t("settings-labs.meeting_auto_join_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.meeting_auto_join_rollback") },
        ],
      }],
    }],
    values: { [FIELD]: opts.enabled },
  };
}

function currentDocument(): ConfigurationDocument {
  const formFactor = currentFormFactor();
  const scope = webUIPlacementScope(formFactor);
  const snapshot = publicPlacementsSnapshot();
  const readOnly = publicPlacementsReadOnly();
  const enabled = projectMeetingAutoJoin(snapshot, formFactor).shown;
  const supported = isPlacementSupported(snapshot, scope);
  const writable = Boolean(snapshot && !readOnly && supported);

  if (!snapshot) {
    return renderDocument({
      enabled: false,
      revision: `unavailable:${scope}:${readOnly ?? "not_ready"}`,
      writable: false,
      disabledReason: t(readOnly === "unsupported" ? "settings-labs.meeting_auto_join_unsupported" : "settings-labs.meeting_auto_join_loading"),
    });
  }

  return renderDocument({
    enabled,
    revision: revisionOf(snapshot.layout.revision, scope, enabled, writable),
    writable,
    disabledReason: writable
      ? undefined
      : t(!supported || readOnly === "unsupported" ? "settings-labs.meeting_auto_join_unsupported" : "settings-labs.meeting_auto_join_loading"),
  });
}

function subscribe(listener: () => void): () => void {
  const stopPlacements = subscribePublicUIPlacements(listener);
  const mq = typeof window !== "undefined" && typeof window.matchMedia === "function" ? window.matchMedia(PHONE) : null;
  const onMedia = () => listener();
  mq?.addEventListener?.("change", onMedia);
  return () => {
    stopPlacements();
    mq?.removeEventListener?.("change", onMedia);
  };
}

export function meetingAutoJoinLabsSource(): ConfigurationSource {
  return {
    key: `labs:${MEETING_AUTO_JOIN_LABS_ID}`,
    read: async () => currentDocument(),
    update: async (update) => {
      const formFactor = currentFormFactor();
      const scope = webUIPlacementScope(formFactor);
      const snapshot = publicPlacementsSnapshot();
      const readOnly = publicPlacementsReadOnly();
      const doc = currentDocument();
      const refused = checkUpdate(doc, update);
      if (refused) throw refused;
      if (!snapshot || readOnly || !isPlacementSupported(snapshot, scope)) {
        throw new ConfigurationError("configuration_unavailable");
      }

      const next = !update.reset?.includes(FIELD) && update.changes?.[FIELD] === true;
      const target = {
        region_id: uIPlacementRegionID(MEETING_AUTO_JOIN_REGION),
        id: uIPlacementID(MEETING_AUTO_JOIN),
      };
      const setOp: UIPlacementEdit = {
        op: "set_visibility",
        target,
        visibility: next ? "pinned" : "hidden",
      };
      const operations: readonly UIPlacementEdit[] = hasLiveEntry(snapshot, scope)
        ? [setOp]
        : [
            {
              op: "adopt_recommendation",
              revision: snapshot.layout.revision,
              recommendation_digest: snapshot.recommendation.digest,
              confirmed: [{ target, leaf: "binding" }],
            },
            setOp,
          ];

      const result = await patchPublicUIPlacements({ base: snapshot, formFactor, operations });
      if (result.status === "saved") {
        return renderDocument({
          enabled: next,
          revision: revisionOf(result.revision, scope, next, true),
          writable: true,
        });
      }
      if (result.status === "conflict" && result.reason !== "outcome_unknown") {
        throw new ConfigurationError("configuration_conflict");
      }
      throw new ConfigurationError("configuration_unavailable");
    },
    subscribe,
  };
}
