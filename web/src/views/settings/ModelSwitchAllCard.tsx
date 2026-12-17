// Switch all models (docs/assistant/model-config.md "Switch all models"): one action on the Everyday models card that
// moves the defaults to another model source after a preview, with one Undo. The hub plans and writes everything; the
// card only gathers the choice, shows the hub's preview and sends it back with the revision it previewed.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { formatNumber, t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { restoreModelOverrides } from "../../lib/model-config-execution";
import {
  conversationPicks, deleteDirectionPin, directionLeadTitle, directionPins, followAcrossAgents, modelSwitchSources, pinnedCounts, putDirectionPin, setFollowAcrossAgents,
  switchAllModels, type FollowAcrossAgents,
} from "../../lib/model-switch-all";
import { exactTime, relativeTime } from "../../lib/relative-time";
import type {
  ModelConversationPick,
  ModelConversationPicks,
  ModelDirectionLead,
  ModelDirectionPin,
  ModelDirectionPins,
  ModelPickSource,
  ModelSwitchAllRequest,
  ModelSwitchAllResult,
  ModelSwitchBinding,
  ModelSwitchSkipped,
  ModelSwitchSource,
} from "../../lib/model-switch-all-wire";
import { Button, Switch, toast } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { pickerInputClass } from "./ModelBindingPickers";

interface Options {
  includeBackground: boolean;
  legacyBackgroundConfirmed: boolean;
  includeOverrides: boolean;
  includeTiers: boolean;
  replaceBalancedTiers: boolean;
  clearRoutines: boolean;
  followDefaults: boolean;
}

const NO_OPTIONS: Options = { includeBackground: false, legacyBackgroundConfirmed: false, includeOverrides: false, includeTiers: false, replaceBalancedTiers: false, clearRoutines: false, followDefaults: false };

/** A pinned skip: a direction lead's own pin, or a conversation whose own model is pinned. */
const isPinnedSkip = (s: ModelSwitchSkipped) => s.code === "pinned_direction" || s.code === "pinned_conversation";
/** Background processing (kb and its overrides) kept unchanged by default unless opted in. */
const isBackgroundKeptSkip = (s: ModelSwitchSkipped) => s.code === "background_kept";

interface PinDraft {
  direction: string;
  name: string;
  provider: string;
  model: string;
  /** The pin's effort, kept as it is: the hub replaces the whole pin on save and this editor has no effort control. */
  effort: string;
}

interface BalancedPick {
  provider: string;
  model: string;
}

const PICK_SOURCE_KEYS: Record<ModelPickSource, string> = {
  app: "settings-modelconfiguration.switch_all_pick_source_app",
  start: "settings-modelconfiguration.switch_all_pick_source_start",
  tier: "settings-modelconfiguration.switch_all_pick_source_tier",
  switch: "settings-modelconfiguration.switch_all_pick_source_switch",
  chat: "settings-modelconfiguration.switch_all_pick_source_chat",
  last_good: "settings-modelconfiguration.switch_all_pick_source_last_good",
};

function pickSourceLabel(source?: ModelPickSource): string {
  return source && source in PICK_SOURCE_KEYS ? t(PICK_SOURCE_KEYS[source]) : "";
}

/** What the list says about a source besides its name: its health when not ok, and the quota it has left. */
export function sourceStatus(s: Pick<ModelSwitchSource, "health" | "health_note" | "quota_left_percent">): string {
  const parts: string[] = [];
  if (s.health !== "ok") parts.push(s.health_note || t(`settings-modelconfiguration.switch_all_health_${s.health}`));
  if (typeof s.quota_left_percent === "number") {
    parts.push(t("settings-modelconfiguration.switch_all_quota_left", { percent: formatNumber(Math.round(s.quota_left_percent)) }));
  }
  return parts.join(" · ");
}

function bindingText(b: ModelSwitchBinding): string {
  const parts = [b.provider_name || b.provider || "", b.model || t("settings-modelconfiguration.switch_all_source_default")];
  if (b.effort) parts.push(b.effort);
  return parts.filter(Boolean).join(" · ");
}

/**
 * revision is the catalog's overrides_revision; onChanged reloads the catalog, so a write or a conflict brings the next
 * revision in (the hub checks it before a preview too, so a stale one would refuse every later request).
 */
export function ModelSwitchAllCard({ manager, revision, onChanged }: { manager?: string; revision: string; onChanged: () => Promise<unknown> | void }) {
  const [open, setOpen] = useState(false);
  const [sources, setSources] = useState<ModelSwitchSource[] | null>(null);
  const [balancedSupported, setBalancedSupported] = useState(false);
  const [backgroundOptInSupported, setBackgroundOptInSupported] = useState(false);
  const [mode, setMode] = useState<"single" | "balanced">("single");
  const [balancedPicks, setBalancedPicks] = useState<BalancedPick[]>([]);
  const [provider, setProvider] = useState("");
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  const [options, setOptions] = useState<Options>(NO_OPTIONS);
  const [preview, setPreview] = useState<ModelSwitchAllResult | null>(null);
  const [previewReplacesBalanced, setPreviewReplacesBalanced] = useState(false);
  const [applied, setApplied] = useState<ModelSwitchAllResult | null>(null);
  const [busy, setBusy] = useState<"" | "preview" | "apply" | "undo">("");
  const [error, setError] = useState("");
  const [undoError, setUndoError] = useState("");
  // Direction pins and the conversations pinned to their own model (docs/assistant/model-config.md "Direction pins",
  // "Pinning a conversation's model"): read once the card shows, so the entry can say how many a switch leaves alone.
  const [pins, setPins] = useState<ModelDirectionPins | null>(null);
  const [picks, setPicks] = useState<ModelConversationPicks | null>(null);
  const [pinDraft, setPinDraft] = useState<PinDraft | null>(null);
  const [pinBusy, setPinBusy] = useState("");
  const [pinsRead, setPinsRead] = useState(0);
  // assistant.follow_defaults_across_agents: a setting of its own, saved at once, not part of the switch's request.
  const [across, setAcross] = useState<FollowAcrossAgents | null>(null);
  const [acrossBusy, setAcrossBusy] = useState(false);
  const legacyBackgroundConfirmed = options.legacyBackgroundConfirmed;
  const requestGeneration = useRef(0);
  const invalidateRequests = useCallback(() => { requestGeneration.current += 1; }, []);

  useEffect(() => {
    let live = true;
    // An older server answers 404 for either: the card then says nothing about pins.
    directionPins(manager).then((body) => live && setPins(body), () => live && setPins(null));
    conversationPicks(manager).then((body) => live && setPicks(body), () => live && setPicks(null));
    return () => { live = false; };
  }, [manager, pinsRead]);
  const counts = pinnedCounts(pins, picks);

  useEffect(() => {
    if (!open) return;
    let live = true;
    followAcrossAgents(manager).then((v) => live && setAcross(v), () => live && setAcross(null));
    return () => { live = false; };
  }, [open, manager]);

  async function saveAcross(on: boolean) {
    if (!across || acrossBusy) return;
    const before = across;
    setAcrossBusy(true); setAcross({ ...across, on });
    try {
      setAcross(await setFollowAcrossAgents(on, manager));
      // The hub's preview depends on it: conversations on another kind of agent follow or keep their agent.
      setPreview(null);
      setPreviewReplacesBalanced(false);
    } catch (e) {
      setAcross(before);
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setAcrossBusy(false); }
  }

  useLayoutEffect(() => {
    // Switching Assistant Managers invalidates cached sources, advertised capabilities, options, and results.
    invalidateRequests();
    setSources(null);
    setBalancedSupported(false);
    setBackgroundOptInSupported(false);
    setMode("single");
    setBalancedPicks([]);
    setProvider("");
    setModel("");
    setEffort("");
    setOptions(NO_OPTIONS);
    setPreview(null);
    setPreviewReplacesBalanced(false);
    setApplied(null);
    setBusy("");
    setError("");
    setUndoError("");
    setPinDraft(null);
  }, [manager, invalidateRequests]);

  useEffect(() => {
    if (!open || sources) return;
    invalidateRequests();
    setOptions((current) => current.legacyBackgroundConfirmed
      ? { ...current, legacyBackgroundConfirmed: false }
      : current);
    let live = true;
    modelSwitchSources(manager).then(
      (body) => {
        if (!live) return;
        const balanced = body.balanced === true;
        const backgroundOptIn = body.background_opt_in === true;
        setSources(body.sources ?? []);
        setBalancedSupported(balanced);
        setBackgroundOptInSupported(backgroundOptIn);
        if (!balanced) setMode("single");
        if (!backgroundOptIn) setOptions((o) => (o.includeBackground ? { ...o, includeBackground: false } : o));
      },
      (e) => live && setError(errorText(e)),
    );
    return () => { live = false; };
  }, [open, sources, manager, invalidateRequests]);

  const source = sources?.find((s) => s.provider === provider);
  const efforts = useMemo(() => source?.models.find((m) => m.id === model)?.efforts ?? [], [source, model]);
  const choose = (next: () => void) => {
    invalidateRequests();
    next();
    setPreview(null);
    setPreviewReplacesBalanced(false);
    setBusy("");
    setError("");
  };
  const isBalanced = balancedSupported && mode === "balanced";
  const balancedLauncherCount = balancedPicks.filter((p) => {
    const s = sources?.find((x) => x.provider === p.provider);
    return s?.group === "launcher" || s?.group === "managed";
  }).length;
  const canPreview = isBalanced
    ? balancedPicks.length >= 2 && balancedPicks.length <= 3 && balancedLauncherCount >= 2
    : Boolean(provider);
  const needsLegacyBackgroundConfirmation = sources !== null && !backgroundOptInSupported;
  const canApply = canPreview
    && (!needsLegacyBackgroundConfirmation || legacyBackgroundConfirmed)
    && busy === ""
    && Boolean(preview)
    && Boolean(preview && (preview.changes.length > 0 || preview.conversations.length > 0 || preview.will_create_profile));

  const toggleBalanced = (prov: string) => choose(() => setBalancedPicks((prev) => {
    if (prev.some((p) => p.provider === prov)) return prev.filter((p) => p.provider !== prov);
    if (prev.length >= 3) return prev;
    return [...prev, { provider: prov, model: "" }];
  }));
  const setBalancedModel = (prov: string, nextModel: string) => choose(() =>
    setBalancedPicks((prev) => prev.map((p) => (p.provider === prov ? { ...p, model: nextModel } : p))));

  // Omit include_background unless the selected Manager advertises background_opt_in and the user explicitly opted in.
  // Older Managers decode ModelSwitchAllRequest strictly (RejectUnknownMembers) and reject unknown keys with HTTP 400.
  const includeBackground = backgroundOptInSupported && options.includeBackground ? true : undefined;
  const request = (dry: boolean, rev: string): ModelSwitchAllRequest => (isBalanced
    ? {
      provider: balancedPicks[0]?.provider ?? "",
      sources: balancedPicks.map((p) => ({ provider: p.provider, model: p.model || undefined })),
      include_background: includeBackground,
      include_overrides: options.includeOverrides,
      include_tiers: true,
      clear_routine_overrides: options.clearRoutines,
      follow_defaults: options.followDefaults,
      dry_run: dry,
      expected_revision: rev,
    }
    : {
      provider, model: model || undefined, effort: effort || undefined,
      include_background: includeBackground, include_overrides: options.includeOverrides,
      include_tiers: options.includeTiers,
      tiers_mode: options.includeTiers ? (options.replaceBalancedTiers ? "all" : "keep_balanced") : undefined,
      clear_routine_overrides: options.clearRoutines, follow_defaults: options.followDefaults,
      dry_run: dry, expected_revision: rev,
    });

  // A 409 means the models changed since the catalog was read: reload it for the new revision, then preview again.
  const fail = async (e: unknown, generation: number) => {
    if (requestGeneration.current !== generation) return;
    if (e instanceof ApiError && e.status === 409) {
      setPreview(null);
      setPreviewReplacesBalanced(false);
      setError(t("settings-modelconfiguration.switch_all_conflict"));
      await onChanged();
      return;
    }
    setError(errorText(e));
  };

  async function runPreview() {
    if (!canPreview) return;
    const generation = ++requestGeneration.current;
    setBusy("preview"); setError(""); setApplied(null);
    const req = request(true, revision);
    try {
      const result = await switchAllModels(req, manager);
      if (requestGeneration.current !== generation) return;
      setPreview(result);
      setPreviewReplacesBalanced(!isBalanced && req.tiers_mode === "all");
    } catch (e) {
      if (requestGeneration.current === generation) await fail(e, generation);
    } finally {
      if (requestGeneration.current === generation) setBusy("");
    }
  }

  useLayoutEffect(() => {
    if (open) return;
    invalidateRequests();
    setSources(null);
    setBalancedSupported(false);
    setBackgroundOptInSupported(false);
    setMode("single");
    setBalancedPicks([]);
    setProvider("");
    setModel("");
    setEffort("");
    setOptions(NO_OPTIONS);
    setPreview(null);
    setPreviewReplacesBalanced(false);
    setBusy("");
    setError("");
  }, [open, invalidateRequests]);

  async function runApply() {
    if (!canApply || !preview || (needsLegacyBackgroundConfirmation && !legacyBackgroundConfirmed)) return;
    const generation = ++requestGeneration.current;
    setBusy("apply"); setError(""); setUndoError("");
    try {
      const result = await switchAllModels(request(false, revision), manager);
      if (requestGeneration.current !== generation) return;
      setApplied(result); setPreview(null); setPreviewReplacesBalanced(false); setBusy(""); setOpen(false); void onChanged();
    } catch (e) {
      if (requestGeneration.current === generation) await fail(e, generation);
    } finally {
      if (requestGeneration.current === generation) setBusy("");
    }
  }

  async function runUndo() {
    if (!applied?.undo_receipt) return;
    setBusy("undo"); setUndoError("");
    try {
      await restoreModelOverrides(applied.undo_receipt, manager);
      setApplied(null);
      toast(t("settings-modelconfiguration.switch_all_undone"), "ok");
      void onChanged();
    } catch (e) {
      // Said on the banner, where Undo is: 410 (the receipt expired) takes Undo away; 409 (changed since) reloads.
      let msg = errorText(e);
      if (e instanceof ApiError && e.status === 410) {
        setApplied((prev) => (prev ? { ...prev, undo_receipt: undefined } : prev));
        msg = t("settings-modelconfiguration.switch_all_undo_expired");
      } else if (e instanceof ApiError && e.status === 409) {
        setApplied((prev) => (prev ? { ...prev, undo_receipt: undefined } : prev));
        msg = t("settings-modelconfiguration.switch_all_undo_conflict");
        void onChanged();
      }
      setUndoError(msg);
      toast(msg, "error");
    } finally { setBusy(""); }
  }

  const sourceName = (provider: string) => sources?.find((s) => s.provider === provider)?.name || provider.replace(/^launcher\./, "");
  const pinText = (pin: Pick<ModelDirectionPin, "provider" | "model" | "effort">) =>
    [sourceName(pin.provider), pin.model || t("settings-modelconfiguration.switch_all_source_default"), pin.effort].filter(Boolean).join(" · ");
  // Only a launcher can be a direction's pin (the server refuses the rest).
  const pinSources = (sources ?? []).filter((s) => s.provider.startsWith("launcher.") && s.health !== "down");

  async function savePin(draft: PinDraft) {
    setPinBusy(draft.direction);
    try {
      const pin = await putDirectionPin(draft.direction, { provider: draft.provider, model: draft.model || undefined, effort: draft.effort || undefined }, manager);
      toast(t("settings-modelconfiguration.switch_all_direction_pin_saved", { name: draft.name, target: pinText(pin) }), "ok");
      setPinDraft(null); setPreview(null); setPreviewReplacesBalanced(false); setPinsRead((n) => n + 1);
    } catch (e) {
      toast(errorText(e), "error");
    } finally { setPinBusy(""); }
  }

  async function clearPin(lead: ModelDirectionLead) {
    setPinBusy(lead.direction_id);
    try {
      await deleteDirectionPin(lead.direction_id, manager);
      toast(t("settings-modelconfiguration.switch_all_direction_pin_cleared", { name: directionLeadTitle(lead) }), "ok");
      setPinDraft((d) => (d?.direction === lead.direction_id ? null : d)); setPreview(null); setPreviewReplacesBalanced(false); setPinsRead((n) => n + 1);
    } catch (e) {
      toast(errorText(e), "error");
    } finally { setPinBusy(""); }
  }

  if (!open) {
    return (
      <div className="mt-2 flex flex-wrap items-center justify-between gap-x-2 gap-y-1 border-t border-line pt-2">
        {applied ? <AppliedBanner result={applied} error={undoError} busy={busy === "undo"} onUndo={() => void runUndo()} /> : (
          <span className="min-w-0 text-submeta text-ink-3">
            {t("settings-modelconfiguration.switch_all_hint")}
            <PinnedCount directions={counts.directions} conversations={counts.conversations} />
          </span>
        )}
        <Button tone="quiet" size="sm" testId="switch-all-open" onClick={() => setOpen(true)}>
          {t("settings-modelconfiguration.switch_all_open")}
        </Button>
      </div>
    );
  }

  const check = (key: keyof Options, label: string, hint?: string, testId: string = key) => (
    <label className="flex items-start gap-2 py-1 text-meta text-ink">
      <input type="checkbox" className="mt-1" checked={options[key]} data-testid={`switch-all-${testId}`}
        onChange={(e) => choose(() => setOptions((o) => ({ ...o, [key]: e.target.checked })))} />
      <span className="min-w-0">
        {label}
        {hint && <span className="block text-submeta text-ink-3">{hint}</span>}
      </span>
    </label>
  );

  return (
    <section data-testid="switch-all-panel" aria-label={t("settings-modelconfiguration.switch_all_title")} className="mt-2 border-t border-line pt-3">
      <div className="mb-2 flex items-center justify-between gap-2">
        <h4 className="text-label font-semibold text-ink">{t("settings-modelconfiguration.switch_all_title")}</h4>
        <Button tone="quiet" size="sm" onClick={() => { setOpen(false); setPreview(null); setPreviewReplacesBalanced(false); setError(""); }}>
          {t("settings-modelconfiguration.switch_all_close")}
        </Button>
      </div>
      <p className="mb-3 text-submeta leading-relaxed text-ink-3">{t("settings-modelconfiguration.switch_all_intro")}</p>
      {!sources && !error && <p className="text-meta text-ink-3">{t("settings-modelconfiguration.switch_all_loading")}</p>}
      {sources && balancedSupported && (
        <div role="radiogroup" aria-label={t("settings-modelconfiguration.switch_all_title")} className="mb-2.5 inline-flex flex-wrap gap-1 rounded-control bg-inset p-0.5">
          {(["single", "balanced"] as const).map((nextMode) => {
            const active = mode === nextMode;
            return (
              <button key={nextMode} type="button" role="radio" aria-checked={active} data-testid={`switch-all-mode-${nextMode}`}
                className={`rounded-control px-2.5 py-1 text-submeta font-medium transition-colors ${active ? "bg-surface text-ink shadow-sm" : "text-ink-3 hover:text-ink"}`}
                onClick={() => choose(() => setMode(nextMode))}>
                {t(`settings-modelconfiguration.switch_all_mode_${nextMode}`)}
              </button>
            );
          })}
        </div>
      )}
      {sources && !isBalanced && (
        <div className="grid gap-2 sm:grid-cols-3">
          <select aria-label={t("settings-modelconfiguration.switch_all_source")} data-testid="switch-all-source" className={pickerInputClass}
            value={provider} onChange={(e) => choose(() => { setProvider(e.target.value); setModel(""); setEffort(""); })}>
            <option value="">{t("settings-modelconfiguration.switch_all_pick_source")}</option>
            {(["launcher", "managed", "api"] as const).map((group) => {
              const list = sources.filter((s) => s.group === group);
              return list.length > 0 && (
                <optgroup key={group} label={t(`settings-modelconfiguration.switch_all_group_${group}`)}>
                  {list.map((s) => (
                    <option key={s.provider} value={s.provider} disabled={s.health === "down"}>
                      {sourceStatus(s) ? `${s.name} (${sourceStatus(s)})` : s.name}
                    </option>
                  ))}
                </optgroup>
              );
            })}
          </select>
          <select aria-label={t("settings-modelconfiguration.switch_all_model")} data-testid="switch-all-model" className={pickerInputClass}
            value={model} disabled={!source} onChange={(e) => choose(() => { setModel(e.target.value); setEffort(""); })}>
            <option value="">{t("settings-modelconfiguration.switch_all_source_default")}</option>
            {source?.models.map((m) => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
          </select>
          <select aria-label={t("settings-modelconfiguration.switch_all_effort")} data-testid="switch-all-effort" className={pickerInputClass}
            value={effort} disabled={!source} onChange={(e) => choose(() => setEffort(e.target.value))}>
            <option value="">{t("settings-modelconfiguration.switch_all_keep_effort")}</option>
            {efforts.map((level) => <option key={level} value={level}>{level}</option>)}
          </select>
        </div>
      )}
      {sources && isBalanced && (
        <div data-testid="switch-all-balanced-picker" className="space-y-2">
          <p className="text-submeta leading-relaxed text-ink-3">{t("settings-modelconfiguration.switch_all_balanced_intro")}</p>
          {(["launcher", "managed", "api"] as const).map((group) => {
            const list = sources.filter((s) => s.group === group);
            if (list.length === 0) return null;
            return (
              <div key={group} className="rounded-control bg-inset px-2.5 py-1.5">
                <p className="mb-1 text-submeta font-medium text-ink-2">{t(`settings-modelconfiguration.switch_all_group_${group}`)}</p>
                <ul className="divide-y divide-line">
                  {list.map((s) => {
                    const picked = balancedPicks.find((p) => p.provider === s.provider);
                    const checked = Boolean(picked);
                    const disabled = s.health === "down" || (!checked && balancedPicks.length >= 3);
                    const status = sourceStatus(s);
                    return (
                      <li key={s.provider} className="py-1.5">
                        <label className={`flex items-start gap-2 text-meta ${disabled ? "text-ink-3 opacity-60" : "text-ink"}`}>
                          <input type="checkbox" className="mt-1 shrink-0" checked={checked} disabled={disabled}
                            data-testid={`switch-all-balanced-source-${s.provider}`} onChange={() => toggleBalanced(s.provider)} />
                          <span className="min-w-0 flex-1">
                            <span className="block break-words">{s.name}</span>
                            {status && (
                              <span className={`block text-submeta ${s.health === "ok" ? "text-ink-3" : "text-orange"}`}>{status}</span>
                            )}
                          </span>
                        </label>
                        {checked && s.models.length > 0 && (
                          <div className="mt-1.5 pl-6">
                            <select aria-label={`${s.name} ${t("settings-modelconfiguration.switch_all_model")}`}
                              data-testid={`switch-all-balanced-model-${s.provider}`} className={pickerInputClass}
                              value={picked?.model ?? ""} onChange={(e) => setBalancedModel(s.provider, e.target.value)}>
                              <option value="">{t("settings-modelconfiguration.switch_all_source_default")}</option>
                              {s.models.map((m) => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
                            </select>
                          </div>
                        )}
                      </li>
                    );
                  })}
                </ul>
              </div>
            );
          })}
          {!canPreview && (
            <p data-testid="switch-all-balanced-hint" className="text-submeta text-ink-3">
              {t("settings-modelconfiguration.switch_all_balanced_min_hint")}
            </p>
          )}
        </div>
      )}
      {!isBalanced && source && sourceStatus(source) && (
        <p data-testid="switch-all-source-status" className={`mt-1 text-submeta ${source.health === "ok" ? "text-ink-3" : "text-orange"}`}>
          {source.name}: {sourceStatus(source)}
        </p>
      )}
      <div className="mt-2">
        {sources && backgroundOptInSupported && check("includeBackground", t("settings-modelconfiguration.switch_all_include_background"), t("settings-modelconfiguration.switch_all_include_background_hint"))}
        {needsLegacyBackgroundConfirmation && (
          <>
            <p data-testid="switch-all-legacy-background-warning" role="note" className="mb-1 text-submeta leading-relaxed text-orange">
              {t("settings-modelconfiguration.switch_all_legacy_background_warning")}
            </p>
            {check("legacyBackgroundConfirmed", t("settings-modelconfiguration.switch_all_legacy_background_confirm"), undefined, "legacy-background-confirm")}
          </>
        )}
        {check("includeOverrides", t("settings-modelconfiguration.switch_all_include_overrides"))}
        {isBalanced ? (
          <label className="flex items-start gap-2 py-1 text-meta text-ink-3">
            <input type="checkbox" className="mt-1" checked disabled data-testid="switch-all-includeTiers" />
            <span className="min-w-0">
              {t("settings-modelconfiguration.switch_all_include_tiers")}
              <span className="block text-submeta text-ink-3">{t("settings-modelconfiguration.switch_all_balanced_tiers_included")}</span>
            </span>
          </label>
        ) : (
          <>
            <label className="flex items-start gap-2 py-1 text-meta text-ink">
              <input type="checkbox" className="mt-1" checked={options.includeTiers} data-testid="switch-all-includeTiers"
                onChange={(e) => choose(() => setOptions((o) => ({
                  ...o,
                  includeTiers: e.target.checked,
                  replaceBalancedTiers: e.target.checked ? o.replaceBalancedTiers : false,
                })))} />
              <span className="min-w-0">{t("settings-modelconfiguration.switch_all_include_tiers")}</span>
            </label>
            <label className={`ml-6 flex items-start gap-2 py-1 text-meta ${options.includeTiers ? "text-ink" : "text-ink-3 opacity-60"}`}>
              <input type="checkbox" className="mt-1 shrink-0"
                checked={options.includeTiers && options.replaceBalancedTiers}
                disabled={!options.includeTiers}
                data-testid="switch-all-replaceBalancedTiers"
                onChange={(e) => choose(() => setOptions((o) => ({ ...o, replaceBalancedTiers: e.target.checked })))} />
              <span className="min-w-0">
                {t("settings-modelconfiguration.switch_all_replace_balanced_tiers")}
                <span className="block text-submeta text-ink-3">{t("settings-modelconfiguration.switch_all_replace_balanced_tiers_hint")}</span>
              </span>
            </label>
          </>
        )}
        {check("clearRoutines", t("settings-modelconfiguration.switch_all_clear_routines"))}
        {check("followDefaults", t("settings-modelconfiguration.switch_all_follow"), t("settings-modelconfiguration.switch_all_follow_hint"))}
      </div>
      {across && <AcrossAgents value={across} busy={acrossBusy} onChange={(on) => void saveAcross(on)} />}
      {pins?.leads && (
        <DirectionPins leads={pins.leads} pins={pins.pins} draft={pinDraft} busy={pinBusy} sources={pinSources} pinText={pinText}
          onDraft={setPinDraft} onSave={(d) => void savePin(d)} onClear={(lead) => void clearPin(lead)} />
      )}
      {error && <p role="alert" className="mt-2 text-meta text-red">{error}</p>}
      {preview && <PreviewList result={preview} replacesBalanced={previewReplacesBalanced} />}
      <WillSkip directions={counts.directions} conversations={options.followDefaults ? counts.conversations : 0} />
      <div className="mt-3 flex flex-wrap justify-end gap-2">
        <Button tone="secondary" size="sm" testId="switch-all-preview" disabled={!canPreview || busy !== ""} busy={busy === "preview"} onClick={() => void runPreview()}>
          {t("settings-modelconfiguration.switch_all_preview")}
        </Button>
        <Button tone="primary" size="sm" testId="switch-all-apply" disabled={!canApply || busy !== ""}
          busy={busy === "apply"} onClick={() => void runApply()}>
          {preview && preview.changes.length > 0
            ? t("settings-modelconfiguration.switch_all_apply", { count: formatNumber(preview.changes.length) })
            : t("settings-modelconfiguration.switch_all_apply_idle")}
        </Button>
      </div>
    </section>
  );
}

function PreviewList({ result, replacesBalanced }: { result: ModelSwitchAllResult; replacesBalanced: boolean }) {
  const pinned = result.skipped.filter(isPinnedSkip);
  const nonPinned = result.skipped.filter((s) => !isPinnedSkip(s));
  const background = nonPinned.filter(isBackgroundKeptSkip);
  const rest = nonPinned.filter((s) => !isBackgroundKeptSkip(s));
  const showsReplaceBalanced = replacesBalanced && result.changes.some((c) => c.kind === "preset" && !c.balanced);
  return (
    <div data-testid="switch-all-preview-list" className="mt-3 rounded-control bg-inset px-3 py-2">
      <p className="mb-1 text-submeta font-medium text-ink-2">
        {result.changes.length === 0
          ? t("settings-modelconfiguration.switch_all_nothing")
          : t("settings-modelconfiguration.switch_all_changes", { count: formatNumber(result.changes.length) })}
      </p>
      {result.will_create_profile && (
        <p data-testid="switch-all-will-create-profile" className="mb-1.5 text-submeta text-ink-2">
          {t("settings-modelconfiguration.switch_all_will_create_profile", { name: result.active_profile_name || result.active_profile_id || "" })}
        </p>
      )}
      {showsReplaceBalanced && (
        <p data-testid="switch-all-replace-balanced-notice" className="mb-1.5 text-submeta text-orange">
          {t("settings-modelconfiguration.switch_all_replace_balanced_preview")}
        </p>
      )}
      <ul className="divide-y divide-line">
        {result.changes.map((c) => {
          const afterBinding = c.after_candidates && c.after_candidates.length > 0
            ? c.after_candidates.map(bindingText).join(" + ")
            : bindingText(c.after);
          const afterText = c.kind === "routine"
            ? t("settings-modelconfiguration.switch_all_routine_follows", { binding: afterBinding })
            : afterBinding;
          return (
            <li key={`${c.kind}:${c.id}`} data-testid={`switch-all-change-${c.id}`} className="py-1.5 text-submeta">
              <div className="flex min-w-0 flex-wrap items-baseline gap-1.5">
                <span className="text-ink">{c.name}</span>
                {c.balanced && (
                  <span data-testid={`switch-all-balanced-badge-${c.id}`} className="rounded-control bg-surface px-1.5 text-ink-2">
                    {t("settings-modelconfiguration.switch_all_balanced_pool_badge")}
                  </span>
                )}
              </div>
              <span className="block break-words text-ink-3">
                {bindingText(c.before)} → {afterText}
              </span>
            </li>
          );
        })}
      </ul>
      {result.conversations.length > 0 && (
        <DisclosureSection lazy className="mt-1" testId="switch-all-conversations" headerTestId="switch-all-conversations-toggle" headerClassName="touch-hit flex w-full min-w-0 items-center gap-2 text-submeta text-ink-2"
          header={t("settings-modelconfiguration.switch_all_conversations_detail", { count: formatNumber(result.conversations.length) })}>
          <ul className="divide-y divide-line">
            {result.conversations.map((c) => <ConversationRow key={`${c.machine_id}:${c.session_id}`} pick={c} />)}
          </ul>
        </DisclosureSection>
      )}
      {background.length > 0 && (
        <div data-testid="switch-all-background-skipped" className="mt-1.5 border-t border-line pt-1.5">
          <p className="text-submeta font-medium text-ink-2">
            {t("settings-modelconfiguration.switch_all_background_skipped", { count: formatNumber(background.length) })}
          </p>
          <ul className="divide-y divide-line">
            {background.map((s) => (
              <li key={`${s.kind}:${s.id}`} data-testid={`switch-all-background-skip-${s.id}`} className="py-1 text-submeta">
                <div className="flex min-w-0 flex-wrap items-baseline gap-1.5">
                  <span className="min-w-0 text-ink">{s.name}</span>
                  <span className="shrink-0 rounded-control bg-surface px-1.5 text-ink-3">
                    {t("settings-modelconfiguration.switch_all_background_kept_badge")}
                  </span>
                </div>
                <span className="block break-words text-ink-3">{s.reason}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
      {pinned.length > 0 && (
        <div data-testid="switch-all-pinned-skipped" className="mt-1">
          <p className="text-submeta text-ink-2">{t("settings-modelconfiguration.switch_all_pinned_skipped", { count: formatNumber(pinned.length) })}</p>
          <ul>
            {pinned.map((s) => (
              <li key={`${s.kind}:${s.id}`} data-testid={`switch-all-pinned-skip-${s.id}`} className="flex min-w-0 items-baseline gap-2 py-0.5 text-submeta">
                <span className="min-w-0 truncate text-ink">{s.name}</span>
                <span className="shrink-0 text-ink-3">{t("settings-modelconfiguration.switch_all_pinned_badge")}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
      {rest.length > 0 && (
        <DisclosureSection lazy className="mt-1" testId="switch-all-skipped" headerClassName="touch-hit flex w-full min-w-0 items-center gap-2 text-submeta text-ink-3"
          header={t("settings-modelconfiguration.switch_all_skipped", { count: formatNumber(rest.length) })}>
          <ul>
            {rest.map((s) => (
              <li key={`${s.kind}:${s.id}`} className="py-1 text-submeta text-ink-3">
                <span className="text-ink-2">{s.name}</span>: {s.reason}
              </li>
            ))}
          </ul>
        </DisclosureSection>
      )}
    </div>
  );
}

/** One conversation that will follow the defaults: its role, the model it has now and when it was set, and what its
 *  next turn does (another launcher of the same agent, or a handoff to another kind of agent). */
function ConversationRow({ pick }: { pick: ModelConversationPick }) {
  const role = pick.role === "main" || pick.role === "supervisor" ? t(`settings-modelconfiguration.switch_all_role_${pick.role}`) : "";
  const sourceLabel = pickSourceLabel(pick.source);
  const when = relativeTime(pick.picked_at);
  const badges = [
    pick.other_engine && t("settings-modelconfiguration.switch_all_other_engine"),
    !pick.other_engine && pick.launcher_change && t("settings-modelconfiguration.switch_all_launcher_change"),
  ].filter(Boolean) as string[];
  return (
    <li data-testid={`switch-all-conversation-${pick.session_id}`} className="py-1.5 text-submeta">
      <div className="flex min-w-0 items-baseline gap-2">
        <span className="min-w-0 truncate text-ink">{pick.title}</span>
        {role && <span className="shrink-0 text-ink-3">{role}</span>}
      </div>
      <span className="block break-words text-ink-3">
        {bindingText(pick.current)}
        {sourceLabel && when && (
          <> · {sourceLabel} · <time dateTime={pick.picked_at} title={exactTime(pick.picked_at)}>{when}</time></>
        )}
        {sourceLabel && !when && <> · {sourceLabel}</>}
        {!sourceLabel && when && (
          <> · <time dateTime={pick.picked_at} title={exactTime(pick.picked_at)}>{t("settings-modelconfiguration.switch_all_picked_at", { time: when })}</time></>
        )}
      </span>
      {badges.length > 0 && (
        <span className="mt-0.5 flex flex-wrap gap-1">
          {badges.map((b) => <span key={b} className="rounded-control bg-surface px-1.5 text-ink-2">{b}</span>)}
        </span>
      )}
    </li>
  );
}

/** assistant.follow_defaults_across_agents, saved at once; when conversation segments are off it cannot take effect. */
function AcrossAgents({ value, busy, onChange }: { value: FollowAcrossAgents; busy: boolean; onChange: (on: boolean) => void }) {
  const label = t("settings-modelconfiguration.switch_all_across_title");
  return (
    <div data-testid="switch-all-across" className="mt-1 flex items-start gap-3 border-t border-line pt-2">
      <span className="min-w-0 flex-1 text-meta text-ink">
        {label}
        <span className="block text-submeta text-ink-3">{t("settings-modelconfiguration.switch_all_across_hint")}</span>
        {value.on && !value.segments && (
          <span data-testid="switch-all-across-needs-segments" className="block text-submeta text-orange">
            {t("settings-modelconfiguration.switch_all_across_needs_segments")}
          </span>
        )}
      </span>
      <Switch on={value.on} disabled={busy} onChange={onChange} label={label} className="shrink-0" />
    </div>
  );
}

function AppliedBanner({ result, error, busy, onUndo }: { result: ModelSwitchAllResult; error: string; busy: boolean; onUndo: () => void }) {
  return (
    <span className="flex min-w-48 flex-1 flex-wrap items-center gap-x-2 text-submeta text-ink-2">
      <span role="status">{t("settings-modelconfiguration.switch_all_done", { count: formatNumber(result.changes.length) })}</span>
      {result.undo_receipt && (
        <Button tone="quiet" size="sm" testId="switch-all-undo" busy={busy} disabled={busy} onClick={onUndo}>
          {t("settings-modelconfiguration.switch_all_undo")}
        </Button>
      )}
      {error && <span role="alert" data-testid="switch-all-undo-error" className="basis-full text-red">{error}</span>}
    </span>
  );
}

/** "Pinned directions: 2 · Pinned conversations: 1" after the entry's hint, when anything is pinned. */
function PinnedCount({ directions, conversations }: { directions: number; conversations: number }) {
  const parts = [
    directions > 0 && t("settings-modelconfiguration.switch_all_pinned_directions", { count: formatNumber(directions) }),
    conversations > 0 && t("settings-modelconfiguration.switch_all_pinned_conversations", { count: formatNumber(conversations) }),
  ].filter(Boolean);
  if (parts.length === 0) return null;
  return <span data-testid="switch-all-pinned-count" className="block text-ink-2">{parts.join(" · ")}</span>;
}

/** Said before a preview: the pinned directions (and, when conversations are to follow, the pinned ones) a switch skips. */
function WillSkip({ directions, conversations }: { directions: number; conversations: number }) {
  // Both: one sentence, not the verb twice.
  const text = directions > 0 && conversations > 0
    ? t("settings-modelconfiguration.switch_all_will_skip_both", { directions: formatNumber(directions), conversations: formatNumber(conversations) })
    : directions > 0
      ? t("settings-modelconfiguration.switch_all_will_skip_directions", { count: formatNumber(directions) })
      : conversations > 0
        ? t("settings-modelconfiguration.switch_all_will_skip_conversations", { count: formatNumber(conversations) })
        : "";
  if (!text) return null;
  return <p data-testid="switch-all-will-skip" className="mt-2 text-right text-submeta text-ink-3">{text}</p>;
}

interface DirectionPinsProps {
  leads: ModelDirectionLead[];
  pins: ModelDirectionPin[];
  draft: PinDraft | null;
  busy: string;
  sources: ModelSwitchSource[];
  pinText: (pin: ModelDirectionPin) => string;
  onDraft: (draft: PinDraft | null) => void;
  onSave: (draft: PinDraft) => void;
  onClear: (lead: ModelDirectionLead) => void;
}

/** Every direction lead, with its pin or "follows the defaults", and the way to pin, change or clear it. */
function DirectionPins({ leads, pins, draft, busy, sources, pinText, onDraft, onSave, onClear }: DirectionPinsProps) {
  const pinOf = (id: string) => pins.find((p) => p.direction_id === id);
  return (
    <div data-testid="direction-pins-section" className="mt-2 border-t border-line pt-2">
      <h5 className="text-meta font-medium text-ink">{t("settings-modelconfiguration.switch_all_directions_title")}</h5>
      <p className="text-submeta text-ink-3">
        {leads.length === 0 ? t("settings-modelconfiguration.switch_all_directions_empty") : t("settings-modelconfiguration.switch_all_directions_desc")}
      </p>
      <ul className="divide-y divide-line">
        {leads.map((lead) => {
          const pin = pinOf(lead.direction_id);
          const editing = draft?.direction === lead.direction_id;
          const name = directionLeadTitle(lead);
          return (
            <li key={lead.direction_id} data-testid={`direction-pin-row-${lead.direction_id}`} className="py-1.5">
              <div className="flex min-w-0 items-center gap-2">
                <div className="min-w-0 flex-1">
                  <div className="truncate text-meta text-ink" data-testid={`direction-pin-title-${lead.direction_id}`}>{name}</div>
                  <div className="truncate text-submeta text-ink-3" data-testid={`direction-pin-status-${lead.direction_id}`}>
                    {pin ? pinText(pin) : t("settings-modelconfiguration.switch_all_direction_follows")}
                  </div>
                </div>
                {!editing && (
                  <div className="flex shrink-0 items-center gap-1">
                    {pin && (
                      <Button tone="quiet" size="sm" testId={`direction-unpin-${lead.direction_id}`} busy={busy === lead.direction_id} disabled={busy !== ""}
                        onClick={() => onClear(lead)}>
                        {t("settings-modelconfiguration.switch_all_direction_unpin")}
                      </Button>
                    )}
                    <Button tone="quiet" size="sm" testId={`direction-pin-${lead.direction_id}`} disabled={busy !== ""}
                      onClick={() => onDraft({ direction: lead.direction_id, name, provider: pin?.provider ?? sources[0]?.provider ?? "", model: pin?.model ?? "", effort: pin?.effort ?? "" })}>
                      {t(pin ? "settings-modelconfiguration.switch_all_direction_edit" : "settings-modelconfiguration.switch_all_direction_pin")}
                    </Button>
                  </div>
                )}
              </div>
              {editing && draft && <PinEditor draft={draft} busy={busy === draft.direction} sources={sources} onDraft={onDraft} onSave={onSave} />}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function PinEditor({ draft, busy, sources, onDraft, onSave }: { draft: PinDraft; busy: boolean; sources: ModelSwitchSource[]; onDraft: (d: PinDraft | null) => void; onSave: (d: PinDraft) => void }) {
  const source = sources.find((s) => s.provider === draft.provider);
  return (
    <div data-testid="direction-pin-editor" className="mt-1.5 grid gap-2 sm:grid-cols-[1fr_1fr_auto]">
      <select aria-label={t("settings-modelconfiguration.switch_all_direction_source")} data-testid="direction-pin-source" className={pickerInputClass}
        value={draft.provider} onChange={(e) => onDraft({ ...draft, provider: e.target.value, model: "" })}>
        {sources.map((s) => <option key={s.provider} value={s.provider}>{s.name}</option>)}
      </select>
      <select aria-label={t("settings-modelconfiguration.switch_all_model")} data-testid="direction-pin-model" className={pickerInputClass}
        value={draft.model} disabled={!source} onChange={(e) => onDraft({ ...draft, model: e.target.value })}>
        <option value="">{t("settings-modelconfiguration.switch_all_source_default")}</option>
        {source?.models.map((m) => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
        {draft.model && !source?.models.some((m) => m.id === draft.model) && <option value={draft.model}>{draft.model}</option>}
      </select>
      <span className="flex justify-end gap-1">
        <Button tone="quiet" size="sm" testId="direction-pin-cancel" disabled={busy} onClick={() => onDraft(null)}>
          {t("settings-modelconfiguration.switch_all_direction_cancel")}
        </Button>
        <Button tone="primary" size="sm" testId="direction-pin-save" busy={busy} disabled={busy || !draft.provider} onClick={() => onSave(draft)}>
          {t("settings-modelconfiguration.switch_all_direction_save")}
        </Button>
      </span>
      <p className="text-submeta text-ink-3 sm:col-span-3">{t("settings-modelconfiguration.switch_all_direction_launchers_only")}</p>
    </div>
  );
}
