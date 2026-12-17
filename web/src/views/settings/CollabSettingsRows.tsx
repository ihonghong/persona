// Shared Hub group collaboration & Feishu roundtable template controls (#18605, #24839).
// Used by both Settings v2 (`NotificationsMessagesCard`) and legacy `MessagesSettings`.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import {
  collabLarkSetting,
  collabSetting,
  listCollabGroups,
  setCollabEnabled,
  setCollabLark,
  type CollabGroup,
  type CollabLarkBinding,
  type CollabLarkChange,
  type CollabLarkRequest,
  type CollabLarkSetting,
} from "../../lib/collab";
import { messagingSourcesStore } from "../../lib/messaging-sources";
import { useStore } from "../../lib/store";
import { Button, Dialog, cx, toast } from "../../ui/atoms";
import { Group, Row, SettingMetaBadge, settingsFieldClass, Switch } from "./SettingsParts";

type CollabState =
  | { status: "loading" }
  | { status: "unavailable" }
  | { status: "ready"; credential: string; enabled: boolean; writable: boolean; busy: boolean };

/**
 * Hub-wide group collaboration toggle plus Feishu roundtable template group controls.
 * - `grouped`: wraps rows in a standalone `<Group>` (legacy `MessagesSettings`).
 * - `hideWhenUnavailable`: hides the rows cleanly when the Hub lacks `/settings/collab` (404)
 *   or denies access (403) so Settings v2 never leaves a dead switch.
 */
export function CollabSettingsRows({
  grouped = false,
  hideWhenUnavailable = false,
}: {
  grouped?: boolean;
  hideWhenUnavailable?: boolean;
}) {
  const readOnlySession = useStore((s) => s.readOnlySession);
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const credentialRef = useRef(credential);
  credentialRef.current = credential;
  const [snapshot, setState] = useState<CollabState>({ status: "loading" });

  useEffect(() => {
    const gen = credential;
    let live = true;
    setState({ status: "loading" });
    collabSetting()
      .then((s) => {
        if (!live || credentialRef.current !== gen) return;
        if (!s || typeof s.enabled !== "boolean") {
          setState({ status: "unavailable" });
          return;
        }
        setState({
          status: "ready",
          credential: gen,
          enabled: s.enabled,
          writable: s.writable !== false,
          busy: false,
        });
      })
      .catch(() => {
        if (live && credentialRef.current === gen) setState({ status: "unavailable" });
      });
    return () => {
      live = false;
    };
  }, [credential]);

  // Never display the previous owner's settings, even before the new read starts.
  const state = snapshot.status === "ready" && snapshot.credential !== credential
    ? { status: "loading" } as const : snapshot;
  if (hideWhenUnavailable && state.status !== "ready") return null;

  // Reflect the pending switch immediately, but read Feishu only after the hub confirms.
  const ready = state.status === "ready" && !state.busy;
  const enabled = state.status === "ready" && state.enabled;
  const busy = state.status === "ready" && state.busy;
  const canWrite = ready && state.writable && !readOnlySession;

  const change = (next: boolean) => {
    if (!canWrite || busy || credentialOwner() !== credential) return;
    const gen = credential;
    setState({ status: "ready", credential: gen, enabled: next, writable: true, busy: true });
    setCollabEnabled(next)
      .then((s) => {
        if (credentialRef.current !== gen) return;
        setState({
          status: "ready",
          credential: gen,
          enabled: s.enabled,
          writable: s.writable !== false,
          busy: false,
        });
        void messagingSourcesStore.refresh();
      })
      .catch((e) => {
        if (credentialRef.current !== gen) return;
        setState((prev) =>
          prev.status === "ready" ? { ...prev, enabled: !next, busy: false } : prev,
        );
        toast(errorText(e), "error");
      });
  };

  const rows = (
    <>
      <Row
        icon={grouped ? undefined : "users"}
        anchor="messages-collab"
        label={
          grouped ? (
            t("settings-messages.collab_label")
          ) : (
            <span className="inline-flex flex-wrap items-center gap-1.5">
              <span>{t("settings-messages.collab_label")}</span>
              <SettingMetaBadge kind="server" />
            </span>
          )
        }
        hint={t("settings-messages.collab_hint")}
        wrapHint
      >
        <Switch
          on={enabled}
          disabled={!canWrite || busy}
          onChange={change}
          label={t("settings-messages.collab_label")}
        />
      </Row>
      {ready && enabled && (
        <CollabLarkRows key={`${credential}-${canWrite}`} canWrite={canWrite} credential={credential} showIcons={!grouped} />
      )}
    </>
  );

  if (grouped) {
    return (
      <Group
        title={t("settings-messages.collab_group")}
        anchor="messages-collab"
        footer={t("settings-messages.collab_footer")}
      >
        {rows}
      </Group>
    );
  }

  return rows;
}

/** Roundtables from Feishu groups (#24839): off by default; needs a template group with a chair and another Agent. */
function CollabLarkRows({
  canWrite,
  credential,
  showIcons,
}: {
  canWrite: boolean;
  credential: string;
  showIcons: boolean;
}) {
  const [lark, setLark] = useState<CollabLarkSetting | null>(null);
  const [groups, setGroups] = useState<CollabGroup[] | null>(null);
  const [readAttempt, setReadAttempt] = useState(0);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [review, setReview] = useState<LarkReview | null>(null);
  const saving = useRef(false);

  useEffect(() => {
    let live = true;
    setBusy(true);
    setFailed(false);
    // The owner can still revoke access if the template list is unavailable.
    Promise.all([collabLarkSetting(), listCollabGroups().catch(() => null)])
      .then(([s, g]) => {
        if (!live || credentialOwner() !== credential) return;
        setLark(typeof s?.enabled === "boolean" ? s : null);
        setGroups(Array.isArray(g?.groups) ? g.groups : null);
      })
      .catch((error) => {
        if (!live || credentialOwner() !== credential) return;
        setLark(null);
        if (!(error instanceof ApiError && [403, 404].includes(error.status))) setFailed(true);
      })
      .finally(() => {
        if (live) setBusy(false);
      });
    return () => { live = false; };
  }, [credential, readAttempt]);

  // Retry the two reads together. No previous decision may survive a new snapshot.
  const retry = () => {
    if (credentialOwner() !== credential) return;
    setReview(null);
    setBusy(true);
    setReadAttempt((n) => n + 1);
  };
  if (failed) return (
    <div className="flex items-center gap-3 px-4 py-3">
      <p role="alert" className="min-w-0 flex-1 text-meta text-red">{t("settings-messages.collab_lark_read_failed")}</p>
      <Button icon="retry" disabled={busy} onClick={retry}>{t("settings.retry")}</Button>
    </div>
  );
  if (!lark) return null;

  const scoped = Array.isArray(lark.requests) && Array.isArray(lark.bindings);
  const hasTemplate = Boolean(lark.template_group_id?.trim());
  const templateMissingFromList = hasTemplate && !groups?.some((g) => g.id === lark.template_group_id);
  const disabled = !canWrite || busy;

  const commit = async (input: CollabLarkChange) => {
    if (disabled || saving.current || credentialOwner() !== credential) return;
    if (!scoped && !("enabled" in input && input.enabled === false)) return;
    saving.current = true;
    setBusy(true);
    try {
      const next = await setCollabLark(input);
      if (credentialOwner() !== credential) return;
      if (typeof next?.enabled !== "boolean") {
        setLark(null);
        retry();
        return;
      }
      setReview(null);
      setLark(next);
      setBusy(false);
    } catch {
      if (credentialOwner() !== credential) return;
      // A write may have succeeded even when its reply was lost. Discard the old authorization
      // and read a fresh snapshot. Never retry a send or restore its old confirmation dialog.
      toast(t("settings-messages.collab_lark_write_failed"), "error");
      setLark(null);
      retry();
    } finally {
      saving.current = false;
    }
  };

  const expand = (item: LarkReview) => {
    if (disabled || !scoped || credentialOwner() !== credential) return;
    setReview(item);
  };
  const save = (input: CollabLarkChange) => {
    if (lark.enabled && scoped && (lark.requests?.length || lark.bindings?.length)) {
      expand({ type: "reset", input });
    } else {
      void commit(input);
    }
  };

  const prompt = review && canWrite && scoped ? reviewPrompt(review) : null;
  const cancel = () => { if (!busy) setReview(null); };
  const confirm = (choice?: Decision) => {
    if (!choice || choice.disabled) return;
    void commit(choice.input);
  };

  return (
    <>
      <Row
        icon={showIcons ? "chat" : undefined}
        anchor="messages-collab-lark"
        label={t("settings-messages.collab_lark_label")}
        hint={scoped ? t("settings-messages.collab_lark_hint") : t("settings-messages.collab_lark_legacy")}
        wrapLabel
        wrapHint
      >
        <Switch
          on={lark.enabled}
          disabled={disabled || (!lark.enabled && (!scoped || !hasTemplate || templateMissingFromList))}
          onChange={(on) => save(on ? { enable_requests: true, template_group_id: lark.template_group_id } : { enabled: false })}
          label={t("settings-messages.collab_lark_label")}
        />
      </Row>
      <Row
        anchor="messages-collab-lark-template"
        label={t("settings-messages.collab_lark_template")}
        hint={t("settings-messages.collab_lark_template_hint")}
        wrapHint
        wrapLabel
        indented
        stackOnNarrow
      >
        <select
          value={lark.template_group_id}
          disabled={disabled || !scoped || !groups}
          onChange={(e) => save({ template_group_id: e.target.value })}
          className={cx(settingsFieldClass, "min-w-40 max-sm:w-full")}
          aria-label={t("settings-messages.collab_lark_template")}
        >
          <option value="" disabled={lark.enabled}>{t("settings-messages.collab_lark_template_none")}</option>
          {templateMissingFromList && (
            <option value={lark.template_group_id}>{lark.template_group_id}</option>
          )}
          {groups?.map((g) => (
            <option key={g.id} value={g.id}>
              {g.name}
            </option>
          ))}
        </select>
      </Row>
      {!groups && scoped && !busy && (
        <p role="alert" className="flex items-center justify-between gap-2 px-4 py-2 text-meta text-red">
          {t("settings-messages.collab_lark_groups_failed")}
          <Button icon="retry" onClick={retry}>{t("settings.retry")}</Button>
        </p>
      )}
      {lark.enabled && scoped && canWrite && (
        <section aria-label={t("settings-messages.collab_lark_access")} className="space-y-2 px-4 py-3 pl-7">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h4 className="text-meta font-medium text-ink">{t("settings-messages.collab_lark_access")}</h4>
            <Button size="sm" disabled={busy} busy={busy && !review} icon="retry" onClick={retry}>
              {t("settings-messages.collab_lark_refresh")}
            </Button>
          </div>
          <p className="text-submeta leading-snug text-ink-3">{t("settings-messages.collab_lark_commands")}</p>
          {!lark.requests?.length && !lark.bindings?.length
            ? <p className="text-meta text-ink-2">{t("settings-messages.collab_lark_empty")}</p>
            : <ul className="divide-y divide-line text-submeta text-ink-2">
              {lark.requests?.map((request) => (
                <li key={request.id} className="flex flex-wrap items-center justify-between gap-2 py-2">
                  <div className="min-w-0">
                    <p className="text-meta text-ink">{t("settings-messages.collab_lark_pending")}</p>
                    <Destination target={request} />
                  </div>
                  <Button disabled={busy} aria-haspopup="dialog" onClick={() => expand({ type: "request", request })}>
                    {t("settings-messages.collab_lark_review_request")}
                  </Button>
                </li>
              ))}
              {lark.bindings?.map((binding) => (
                <li key={binding.id} className="flex flex-wrap items-center justify-between gap-2 py-2">
                  <div className="min-w-0">
                    <p className="text-meta text-ink">{t("settings-messages.collab_lark_approved")}</p>
                    <Destination target={binding} />
                    {binding.delivery_failed && <p className="text-orange">{t("settings-messages.collab_lark_delivery_failed")}</p>}
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    {binding.summary && (
                      <Button disabled={busy} aria-haspopup="dialog" onClick={() => expand({ type: "summary", binding })}>
                        {t("settings-messages.collab_lark_review_summary")}
                      </Button>
                    )}
                    <Button disabled={busy} tone="quiet" aria-haspopup="dialog" onClick={() => expand({ type: "revoke", binding })}>
                      {t("settings-messages.collab_lark_review_revoke")}
                    </Button>
                  </div>
                </li>
              ))}
            </ul>}
        </section>
      )}
      {prompt && (
        <Dialog open title={prompt.title} onClose={cancel} footer={
          <div className="flex flex-wrap items-center justify-end gap-2">
            <Button tone="quiet" disabled={busy} onClick={cancel}>{t("common.cancel")}</Button>
            {busy ? <span role="status">{t("settings-messages.collab_lark_saving")}</span> : (
              <>
                {prompt.decline && (
                  <Button tone="danger" onClick={() => confirm(prompt.decline)}>{prompt.decline.label}</Button>
                )}
                <Button disabled={prompt.accept.disabled} tone={prompt.decline ? "primary" : "danger"} onClick={() => confirm(prompt.accept)}>
                  {prompt.accept.label}
                </Button>
              </>
            )}
          </div>
        }>
          <div className="space-y-3 text-meta leading-relaxed text-ink-2">{prompt.body}</div>
        </Dialog>
      )}
    </>
  );
}

type LarkReview =
  | { type: "request"; request: CollabLarkRequest }
  | { type: "summary" | "revoke"; binding: CollabLarkBinding }
  | { type: "reset"; input: CollabLarkChange };

function knownDestination(target: CollabLarkBinding | CollabLarkRequest) {
  return Boolean(target.id && target.chat_id && target.root_id && (target.mode === "chat" || target.mode === "topic"));
}

function Destination({ target }: { target: CollabLarkBinding | CollabLarkRequest }) {
  if (!knownDestination(target)) return <span className="text-orange">{t("settings-messages.collab_lark_unknown")}</span>;
  return (
    <div className="break-all">
      {target.chat_name && <bdi className="text-ink">{target.chat_name}</bdi>}
      <div>{t("settings-messages.collab_lark_chat", { chat: target.chat_id })}</div>
      <div>
        {target.mode === "topic"
          ? t("settings-messages.collab_lark_thread", { root: target.root_id })
          : t("settings-messages.collab_lark_reply", { root: target.root_id })}
      </div>
    </div>
  );
}

type Decision = { label: string; input: CollabLarkChange; disabled?: boolean };
type ReviewPrompt = { title: string; body: React.ReactNode; accept: Decision; decline?: Decision };

// Keep the exact destination, the text shown to the owner and the authorized ID together.
function reviewPrompt(review: LarkReview): ReviewPrompt | null {
  switch (review.type) {
    case "request": {
      const { request } = review;
      return {
        title: t("settings-messages.collab_lark_request_title"),
        body: (
          <>
            <Destination target={request} />
            <div className="rounded-control bg-inset p-3">
              <p dir="auto" className="whitespace-pre-wrap break-words text-ink">{request.topic}</p>
              <p className="mt-1 break-words">{request.members?.join(", ")}</p>
            </div>
            <p>{t("settings-messages.collab_lark_allow_hint")}</p>
          </>
        ),
        decline: { label: t("settings-messages.collab_lark_deny"), input: { reject_request: request.id } },
        accept: {
          label: t("settings-messages.collab_lark_approve"),
          disabled: !knownDestination(request) || !request.members?.length,
          input: { approve_request: request.id },
        },
      };
    }
    case "summary": {
      const { binding } = review;
      const summary = binding.summary;
      if (!summary) return null;
      return {
        title: t("settings-messages.collab_lark_summary_title"),
        body: (
          <>
            <Destination target={binding} />
            <p dir="auto" className="rounded-control bg-inset p-3 whitespace-pre-wrap break-words text-ink">{summary.text}</p>
            <p>{t("settings-messages.collab_lark_summary_hint")}</p>
          </>
        ),
        decline: { label: t("settings-messages.collab_lark_discard"), input: { discard_summary: summary.id } },
        accept: {
          label: t("settings-messages.collab_lark_share"),
          disabled: !knownDestination(binding) || !summary.id || !summary.text,
          input: { share_summary: summary.id },
        },
      };
    }
    case "revoke":
      return {
        title: t("settings-messages.collab_lark_revoke_title"),
        body: <><Destination target={review.binding} /><p>{t("settings-messages.collab_lark_revoke_hint")}</p></>,
        accept: { label: t("settings-messages.collab_lark_revoke"), input: { revoke_binding: review.binding.id } },
      };
    case "reset":
      return {
        title: t("settings-messages.collab_lark_reset_title"),
        body: <p>{t("settings-messages.collab_lark_reset_hint")}</p>,
        accept: { label: t("settings-messages.collab_lark_reset"), input: review.input },
      };
  }
}
