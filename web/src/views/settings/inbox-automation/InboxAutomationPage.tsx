import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText, isAbort } from "../../../lib/api";
import { Loading, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { ApprovalDialog, PendingBar } from "./ApprovalCard";
import { AuditPanel } from "./AuditPanel";
import { RuleEditorDialog, ScriptEditorDialog, SourceEditorDialog } from "./Editors";
import { MasterControl, auditErrorCount } from "./MasterControl";
import { RulesPanel, ScriptsPanel, SourcesPanel } from "./panels";
import { computeDiffs, type ConfigDiff } from "./diff";
import { validateConfig } from "./validation";
import {
  emptyConfig,
  type AutomationRule,
  type AuditEntry,
  type CommandSource,
  type InboxAutomationConfig,
  type WhitelistedScript,
} from "./types";

export type InboxAutomationTab = "rules" | "sources" | "scripts" | "audit";

export interface InboxAutomationData {
  config: InboxAutomationConfig;
  audit: AuditEntry[];
  /** false when the server does not yet serve the keys (older hub). */
  available: boolean;
}

export type InboxSubmitOutcome = "applied" | "approved" | "declined" | "pending";

export interface InboxAutomationApi {
  load: (signal?: AbortSignal) => Promise<InboxAutomationData>;
  /** Submit the whole validated document; resolves with the phone approval outcome. */
  submit: (config: InboxAutomationConfig) => Promise<InboxSubmitOutcome>;
}

interface EditorState {
  kind: "source" | "script" | "rule";
  initial: CommandSource | WhitelistedScript | AutomationRule | null;
}

export function InboxAutomationPage({ api, initialTab = "rules" }: { api: InboxAutomationApi; initialTab?: InboxAutomationTab }) {
  const [loadState, setLoadState] = useState<"loading" | "ready" | "error" | "unsupported">("loading");
  const [loadError, setLoadError] = useState("");
  const [committed, setCommitted] = useState<InboxAutomationConfig>(emptyConfig());
  const [draft, setDraft] = useState<InboxAutomationConfig>(emptyConfig());
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [tab, setTab] = useState<InboxAutomationTab>(initialTab);
  const [editor, setEditor] = useState<EditorState | null>(null);
  const [approvalOpen, setApprovalOpen] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [jsonOpen, setJsonOpen] = useState(false);
  const mounted = useRef(true);

  const reload = useCallback(() => {
    const controller = new AbortController();
    setLoadState("loading");
    api.load(controller.signal).then(
      (data) => {
        if (!mounted.current) return;
        if (!data.available) {
          setLoadState("unsupported");
          return;
        }
        setCommitted(data.config);
        setDraft(JSON.parse(JSON.stringify(data.config)) as InboxAutomationConfig);
        setAudit(data.audit);
        setLoadState("ready");
      },
      (e: unknown) => {
        if (!mounted.current || isAbort(e)) return;
        setLoadError(errorText(e));
        setLoadState("error");
      },
    );
    return () => controller.abort();
  }, [api]);

  useEffect(() => {
    mounted.current = true;
    const stop = reload();
    return () => {
      mounted.current = false;
      stop?.();
    };
  }, [reload]);

  const diffs: ConfigDiff[] = useMemo(() => computeDiffs(committed, draft), [committed, draft]);
  const pending = diffs.length > 0;
  const errorCount = useMemo(() => auditErrorCount(audit), [audit]);

  const mutateDraft = useCallback((fn: (next: InboxAutomationConfig) => void) => {
    setDraft((prev) => {
      const next: InboxAutomationConfig = JSON.parse(JSON.stringify(prev));
      fn(next);
      return next;
    });
  }, []);

  const toggleEnabled = (next: boolean) => mutateDraft((d) => { d.enabled = next; });

  // ── Source CRUD ──
  const saveSource = (value: CommandSource) => {
    mutateDraft((d) => {
      const i = d.sources.findIndex((s) => s.id === value.id);
      if (i >= 0) d.sources[i] = value;
      else d.sources.push(value);
    });
    setEditor(null);
    toast(t("settings-inbox-automation.draft_saved_toast"));
  };
  const deleteSource = (id: string) => mutateDraft((d) => { d.sources = d.sources.filter((s) => s.id !== id); });
  const toggleSource = (id: string, enabled: boolean) => mutateDraft((d) => {
    const s = d.sources.find((x) => x.id === id);
    if (s) s.enabled = enabled;
  });

  // ── Script CRUD ──
  const saveScript = (value: WhitelistedScript) => {
    mutateDraft((d) => {
      const i = d.scripts.findIndex((s) => s.id === value.id);
      if (i >= 0) d.scripts[i] = value;
      else d.scripts.push(value);
    });
    setEditor(null);
    toast(t("settings-inbox-automation.draft_saved_toast"));
  };
  const deleteScript = (id: string) => mutateDraft((d) => { d.scripts = d.scripts.filter((s) => s.id !== id); });
  const toggleScript = (id: string, enabled: boolean) => mutateDraft((d) => {
    const s = d.scripts.find((x) => x.id === id);
    if (s) s.enabled = enabled;
  });

  // ── Rule CRUD ──
  const saveRule = (value: AutomationRule) => {
    mutateDraft((d) => {
      const i = d.rules.findIndex((r) => r.id === value.id);
      if (i >= 0) d.rules[i] = value;
      else d.rules.push(value);
    });
    setEditor(null);
    toast(t("settings-inbox-automation.draft_saved_toast"));
  };
  const deleteRule = (id: string) => mutateDraft((d) => { d.rules = d.rules.filter((r) => r.id !== id); });

  const discard = () => {
    setDraft(JSON.parse(JSON.stringify(committed)) as InboxAutomationConfig);
    toast(t("settings-inbox-automation.rejected_toast"));
  };

  const submit = async () => {
    const problems = validateConfig(draft);
    if (problems.length > 0) {
      const first = problems[0]!;
      const capKey = first === "too_many_sources"
        ? "settings-inbox-automation.err_too_many_sources"
        : first === "too_many_scripts"
          ? "settings-inbox-automation.err_too_many_scripts"
          : first === "too_many_rules"
            ? "settings-inbox-automation.err_too_many_rules"
            : "settings-inbox-automation.validation_failed";
      toast(t(capKey), "error");
      return;
    }
    setSubmitting(true);
    try {
      const outcome = await api.submit(draft);
      setApprovalOpen(false);
      if (outcome === "declined") {
        setDraft(JSON.parse(JSON.stringify(committed)) as InboxAutomationConfig);
        toast(t("settings-inbox-automation.rejected_toast"), "error");
      } else if (outcome === "pending") {
        toast(t("settings-inbox-automation.approval_sent_toast"), "info");
      } else {
        toast(t("settings-inbox-automation.approved_toast"), "ok");
        reload();
      }
    } catch (e) {
      toast(t("settings-inbox-automation.save_failed", { error: errorText(e) }), "error");
    } finally {
      setSubmitting(false);
    }
  };

  if (loadState === "loading") {
    return <div className="flex justify-center py-16"><Loading label={t("settings-inbox-automation.loading")} /></div>;
  }
  if (loadState === "unsupported") {
    return (
      <div className="rounded-card bg-surface p-6 text-center shadow-card">
        <Icon name="info" size={20} className="mx-auto text-orange" />
        <p className="mt-2 text-meta font-medium text-ink">{t("settings-inbox-automation.unsupported")}</p>
      </div>
    );
  }
  if (loadState === "error") {
    return (
      <div className="rounded-card bg-surface p-6 text-center shadow-card">
        <p className="text-meta text-red">{t("settings-inbox-automation.load_failed")}{t("settings-inbox-automation.colon")}{loadError}</p>
        <button type="button" onClick={reload} className="mt-3 rounded-control bg-accent px-3 py-2 text-meta font-semibold text-white">{t("settings-inbox-automation.retry")}</button>
      </div>
    );
  }

  const tabs: { id: InboxAutomationTab; label: string; count: number }[] = [
    { id: "rules", label: t("settings-inbox-automation.tab_rules"), count: draft.rules.length },
    { id: "sources", label: t("settings-inbox-automation.tab_sources"), count: draft.sources.length },
    { id: "scripts", label: t("settings-inbox-automation.tab_scripts"), count: draft.scripts.length },
    { id: "audit", label: t("settings-inbox-automation.tab_audit"), count: audit.length },
  ];

  const mobileStatus = draft.enabled
    ? pending ? t("settings-inbox-automation.mobile_pending") : t("settings-inbox-automation.mobile_on")
    : t("settings-inbox-automation.mobile_off");

  return (
    <div className="mx-auto flex w-full max-w-[760px] flex-col gap-4 pb-24" data-inbox-automation-page>
      <header className="flex flex-col gap-2">
        <div className="flex items-center gap-2 text-submeta text-ink-3">
          <span>{t("settings-inbox-automation.breadcrumb_flow")}</span>
          <span className="max-sm:ml-auto inline-flex items-center rounded-chip bg-green-tint px-2 py-0.5 font-semibold text-green max-sm:inline-flex sm:hidden">
            {mobileStatus}
          </span>
        </div>
        <h1 className="text-card-title font-semibold text-ink">{t("settings-inbox-automation.title")}</h1>
        <p className="text-meta leading-relaxed text-ink-2">{t("settings-inbox-automation.subtitle")}</p>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-control bg-inset px-3 py-2">
          <span className="text-submeta text-ink-3">{t("settings-inbox-automation.scope_label")}</span>
          <span className="inline-flex items-center gap-1.5">
            <span className="text-submeta text-ink-3">{t("settings-inbox-automation.key_config")}</span>
            <code className="rounded-chip bg-field px-1.5 py-0.5 font-mono text-submeta text-accent-ink">assistant.inbox_automation</code>
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="text-submeta text-ink-3">{t("settings-inbox-automation.key_audit")}</span>
            <code className="rounded-chip bg-field px-1.5 py-0.5 font-mono text-submeta text-ink-3">assistant.inbox_automation_audit</code>
          </span>
        </div>
      </header>

      <MasterControl
        config={draft}
        auditCount={audit.length}
        errorCount={errorCount}
        pending={pending}
        onToggleEnabled={toggleEnabled}
        onJumpTab={setTab}
      />

      <div role="tablist" aria-label={t("settings-inbox-automation.title")} data-inbox-tabs className="flex gap-5 overflow-x-auto border-b border-line">
        {tabs.map((tb) => {
          const active = tab === tb.id;
          return (
            <button key={tb.id} type="button" role="tab" aria-selected={active} data-inbox-tab={tb.id}
              onClick={() => setTab(tb.id)}
              className={[
                "inline-flex min-h-10 shrink-0 items-center gap-1.5 whitespace-nowrap border-b-2 pb-2.5 pt-1 text-meta transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent",
                active ? "border-ink font-semibold text-ink" : "border-transparent font-medium text-ink-3 hover:text-ink-2",
              ].join(" ")}>
              <span>{tb.label}</span>
              <span className={[
                "inline-flex h-5 min-w-5 items-center justify-center rounded-full px-1.5 text-submeta font-medium tabular-nums",
                active ? "bg-ink text-surface" : "bg-inset text-ink-2",
              ].join(" ")}>{tb.count}</span>
            </button>
          );
        })}
      </div>

      <div role="tabpanel">
        {tab === "rules" && (
          <RulesPanel
            rules={draft.rules}
            scripts={draft.scripts}
            onAdd={() => setEditor({ kind: "rule", initial: null })}
            onEdit={(r) => setEditor({ kind: "rule", initial: r })}
            onDelete={deleteRule}
            onGoScripts={() => setTab("scripts")}
          />
        )}
        {tab === "sources" && (
          <SourcesPanel
            sources={draft.sources}
            onAdd={() => setEditor({ kind: "source", initial: null })}
            onEdit={(s) => setEditor({ kind: "source", initial: s })}
            onDelete={deleteSource}
            onToggle={toggleSource}
          />
        )}
        {tab === "scripts" && (
          <ScriptsPanel
            scripts={draft.scripts}
            rules={draft.rules}
            onAdd={() => setEditor({ kind: "script", initial: null })}
            onEdit={(s) => setEditor({ kind: "script", initial: s })}
            onDelete={deleteScript}
            onToggle={toggleScript}
          />
        )}
        {tab === "audit" && <AuditPanel entries={audit} />}
      </div>

      <div className="overflow-hidden rounded-card bg-surface shadow-card">
        <button type="button" onClick={() => setJsonOpen((v) => !v)} aria-expanded={jsonOpen}
          className="flex w-full items-center gap-2 px-3.5 py-3 text-left text-meta font-medium text-ink-2 hover:bg-hover">
          <Icon name="chevron-right" size={12} stroke={2.4} className={`transition-transform ${jsonOpen ? "rotate-90" : ""}`} />
          <span>{t("settings-inbox-automation.json_title")}</span>
          <span className="ml-auto text-submeta text-ink-3">{t("settings-inbox-automation.json_hint")}</span>
        </button>
        {jsonOpen && (
          <pre className="max-h-96 overflow-auto border-t border-line bg-inset p-3.5 font-mono text-submeta leading-relaxed text-ink-2">
            {JSON.stringify(stripMeta(draft), null, 2)}
          </pre>
        )}
      </div>

      <p className="px-1 text-submeta text-ink-3">{t("settings-inbox-automation.footnote_contract")}</p>

      <PendingBar count={diffs.length} onDiscard={discard} onOpenApproval={() => setApprovalOpen(true)} />

      <SourceEditorDialog open={editor?.kind === "source"} initial={editor?.kind === "source" ? (editor.initial as CommandSource | null) : null}
        onClose={() => setEditor(null)} onSubmit={saveSource} />
      <ScriptEditorDialog open={editor?.kind === "script"} initial={editor?.kind === "script" ? (editor.initial as WhitelistedScript | null) : null}
        onClose={() => setEditor(null)} onSubmit={saveScript} />
      <RuleEditorDialog open={editor?.kind === "rule"} initial={editor?.kind === "rule" ? (editor.initial as AutomationRule | null) : null}
        scripts={draft.scripts} onClose={() => setEditor(null)} onSubmit={saveRule} />
      <ApprovalDialog open={approvalOpen} diffs={diffs} submitting={submitting}
        onClose={() => setApprovalOpen(false)} onSubmit={submit} />
    </div>
  );
}

/** Wire document without presentation-only fields; matches stripMeta in the prototype. */
function stripMeta(cfg: InboxAutomationConfig): InboxAutomationConfig {
  return {
    enabled: cfg.enabled,
    sources: cfg.sources.map((s) => ({
      id: s.id, name: s.name, enabled: s.enabled, command: s.command,
      ...(s.args?.length ? { args: s.args } : {}),
      interval_seconds: s.interval_seconds, timeout_seconds: s.timeout_seconds,
      format: s.format, tier: s.tier,
      ...(s.tags?.length ? { tags: s.tags } : {}),
    })),
    scripts: cfg.scripts.map((sc) => ({
      id: sc.id, name: sc.name, enabled: sc.enabled, path: sc.path,
      ...(sc.args?.length ? { args: sc.args } : {}),
      timeout_seconds: sc.timeout_seconds,
    })),
    rules: cfg.rules.map((r) => ({
      id: r.id, ...(r.name ? { name: r.name } : {}),
      source: r.source, tag: r.tag, value: r.value, script_id: r.script_id,
    })),
  };
}
