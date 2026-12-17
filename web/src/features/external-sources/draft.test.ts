import { describe, expect, it } from "vitest";
import { policyDraft, policyInput, referenceDraft, referenceInput, refKey, emptyPolicyDraft } from "./draft";

describe("external source drafts", () => {
  it("uses the exact Inbox reference at each selected level", () => {
    const ref = {
      provider: "lark", channel: "2",
      container: { kind: "chat", id: "oc_example" }, item: { kind: "thread", id: "topic/AbC" },
    };
    const draft = referenceDraft(ref);
    expect(referenceInput(draft)).toEqual(ref);
    expect(referenceInput({ ...draft, scope: "container" })).toEqual({
      provider: "lark", channel: "2", container: ref.container,
    });
    expect(referenceInput({ ...draft, scope: "channel" })).toEqual({ provider: "lark", channel: "2" });
  });

  it("keeps mail's account-wide threads and requires an account and valid nodes", () => {
    const ref = { provider: "mail", channel: "mail-1", item: { kind: "thread", id: "Conversation/42" } };
    expect(referenceInput(referenceDraft(ref))).toEqual(ref);
    expect(referenceInput(referenceDraft({ ...ref, channel: "" }))).toBeNull();
    expect(referenceInput(referenceDraft({ ...ref, provider: "lark" }))).toBeNull();
    expect(referenceInput(referenceDraft({ provider: "github", item: { kind: "issue", id: "17" } }))).toBeNull();
  });

  it("omits inherited fields and preserves an explicit empty filter", () => {
    expect(policyInput(emptyPolicyDraft)).toEqual({});
    expect(policyInput({ ...emptyPolicyDraft, filter: "replace" })).toEqual({ pre_filter: {} });
    expect(policyInput({
      ...emptyPolicyDraft, mode: "digest", interval: "30", role: "owner", newItem: "auto_todo",
      filter: "replace", kinds: " review_requested \ncomment\nreview_requested ", keywords: " release\n \nrelease\nreview ", mentions: "team", senders: "sender",
    })).toEqual({
      mode: "digest", digest_interval_minutes: 30, action_role: "owner", new_item_policy: "auto_todo",
      pre_filter: { kinds: ["review_requested", "comment"], keywords: ["release", "review"], mentions: ["team"], senders: ["sender"] },
    });
  });

  it("loads saved kinds back into the draft", () => {
    const draft = policyDraft({ pre_filter: { kinds: ["review_requested", "comment"] } });
    expect(draft.kinds).toBe("review_requested\ncomment");
  });

  it("supports an interval override on inherited mode and excludes it from explicitly incompatible modes", () => {
    expect(policyInput({ ...emptyPolicyDraft, interval: "60" })).toEqual({ digest_interval_minutes: 60 });
    expect(policyInput({ ...emptyPolicyDraft, mode: "realtime", interval: "60" })).toEqual({ mode: "realtime" });
    expect(policyInput({ ...emptyPolicyDraft, mode: "digest", interval: "525601" })).toBeNull();
    expect(policyInput({ ...emptyPolicyDraft, mode: "digest", interval: "3.5" })).toBeNull();
    expect(policyInput({ ...emptyPolicyDraft, filter: "replace", keywords: "経".repeat(86) })).toBeNull();
  });

  it("normalizes aliased and mixed-case providers in referenceDraft so container and item scopes remain valid", () => {
    const feishuDraft = referenceDraft({ provider: "feishu", channel: "2" });
    expect(feishuDraft.provider).toBe("lark");
    expect(feishuDraft.container.kind).toBe("chat");
    expect(feishuDraft.item.kind).toBe("thread");
    expect(referenceInput({ ...feishuDraft, scope: "container", container: { ...feishuDraft.container, id: "oc_1" } })).toEqual({
      provider: "lark", channel: "2", container: { kind: "chat", id: "oc_1" },
    });

    const emailDraft = referenceDraft({ provider: "email", channel: "mail-1" });
    expect(emailDraft.provider).toBe("mail");
    expect(emailDraft.container.kind).toBe("mailbox");
    expect(emailDraft.item.kind).toBe("thread");
    expect(referenceInput({ ...emailDraft, scope: "item", item: { ...emailDraft.item, id: "t-9" } })).toEqual({
      provider: "mail", channel: "mail-1", item: { kind: "thread", id: "t-9" },
    });

    const upperDraft = referenceDraft({
      provider: " GitHub ",
      container: { kind: " Repository ", id: "example/web" },
      item: { kind: " Pull_Request ", id: "7" },
    });
    expect(upperDraft.provider).toBe("github");
    expect(upperDraft.container.kind).toBe("repository");
    expect(upperDraft.item.kind).toBe("pull_request");
  });

  it("canonicalizes provider aliases, whitespace, node kinds, and blank node IDs in refKey", () => {
    expect(refKey({ provider: "feishu", channel: "2" })).toBe(refKey({ provider: "lark", channel: " 2 " }));
    expect(refKey({ provider: "email", channel: "acct", container: { kind: "Mailbox", id: " INBOX " } })).toBe(
      refKey({ provider: "mail", channel: "acct", container: { kind: "mailbox", id: "INBOX" } }),
    );
    expect(refKey({ provider: "lark", channel: "2", container: { kind: "chat", id: "   " } })).toBe(
      refKey({ provider: "lark", channel: "2" }),
    );
  });

  it("trims blank intervals as inherited and rejects non-decimal interval literals in policyInput", () => {
    expect(policyInput({ ...emptyPolicyDraft, interval: "   " })).toEqual({});
    expect(policyInput({ ...emptyPolicyDraft, mode: "digest", interval: "   " })).toEqual({ mode: "digest" });
    expect(policyInput({ ...emptyPolicyDraft, mode: "digest", interval: " 45 " })).toEqual({
      mode: "digest", digest_interval_minutes: 45,
    });
    for (const bad of ["0x10", "1e2", "10.0", "+10", "0b11"]) {
      expect(policyInput({ ...emptyPolicyDraft, mode: "digest", interval: bad })).toBeNull();
    }
  });
});
