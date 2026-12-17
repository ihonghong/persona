// HTTP adapter for the inbox automation settings surface.
//
// The server contract (PR #32859) stores the document under
// assistant.inbox_automation and the read-only ring under
// assistant.inbox_automation_audit. The Web reaches them through the dedicated
// manager-scoped /assistant/inbox-automation document route; every write creates
// a DecisionInPerson owner card and the page polls the approval status, exactly
// like the outbound-messages settings flow.
import { api, ApiError } from "../../../lib/api";
import { MANAGER_HEADER } from "../../../lib/manager-choice";
import { parseAudit, parseConfig, type AuditEntry, type InboxAutomationConfig } from "./types";
import type { InboxAutomationApi, InboxAutomationData, InboxSubmitOutcome } from "./InboxAutomationPage";

export const INBOX_AUTOMATION_PATH = "/assistant/inbox-automation";

interface DocumentResponse {
  config?: unknown;
  audit?: unknown;
  /** Older servers may return the raw document at the top level. */
  enabled?: unknown;
  entries?: unknown;
  approval_id?: string;
  status?: "pending" | "approved" | "declined" | "failed" | "unchanged";
}

function managerHeaders(manager?: string): Record<string, string> {
  return manager ? { [MANAGER_HEADER]: manager } : {};
}

export function createInboxAutomationApi(manager?: string): InboxAutomationApi {
  const headers = managerHeaders(manager);

  return {
    async load(signal?: AbortSignal): Promise<InboxAutomationData> {
      let body: DocumentResponse;
      try {
        body = await api<DocumentResponse>(INBOX_AUTOMATION_PATH, { headers, signal });
      } catch (e) {
        if (e instanceof ApiError && (e.status === 404 || e.status === 405)) {
          return { config: parseConfig(null), audit: [], available: false };
        }
        throw e;
      }
      const rawConfig = body.config !== undefined ? body.config : (body.enabled !== undefined ? body : null);
      const rawAudit = body.audit !== undefined ? body.audit : body.entries;
      const config = parseConfig(rawConfig);
      const audit: AuditEntry[] = parseAudit(rawAudit);
      return { config, audit, available: true };
    },

    async submit(config: InboxAutomationConfig): Promise<InboxSubmitOutcome> {
      const receipt = await api<DocumentResponse>(INBOX_AUTOMATION_PATH, {
        method: "POST",
        headers: { ...headers, "Content-Type": "application/json" },
        body: JSON.stringify({ config }),
      });
      const approvalId = receipt.approval_id;
      if (!approvalId) {
        // A server that applies the document directly (or reports unchanged).
        return receipt.status === "unchanged" ? "applied" : "applied";
      }
      if (receipt.status && receipt.status !== "pending") return receipt.status as InboxSubmitOutcome;
      return waitForApproval(approvalId, headers);
    },
  };
}

const POLL_INTERVAL_MS = 2000;
const POLL_TIMEOUT_MS = 15 * 60 * 1000;

async function waitForApproval(approvalId: string, headers: Record<string, string>): Promise<InboxSubmitOutcome> {
  const deadline = Date.now() + POLL_TIMEOUT_MS;
  for (;;) {
    const body = await api<DocumentResponse>(`${INBOX_AUTOMATION_PATH}?approval=${encodeURIComponent(approvalId)}`, { headers });
    if (body.status && body.status !== "pending") {
      if (body.status === "approved" || body.status === "unchanged") return "approved";
      if (body.status === "declined") return "declined";
      throw new Error("approval_failed");
    }
    if (Date.now() > deadline) return "pending";
    await new Promise((resolve) => setTimeout(resolve, POLL_INTERVAL_MS));
  }
}
