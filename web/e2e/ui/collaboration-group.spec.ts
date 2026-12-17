import { AGENT_SESSION, AT, MACHINE, MAIN_SESSION, expect, test } from "./fixtures/mock-hub";
import { expectInsideViewport, expectNoHorizontalOverflow } from "./fixtures/assertions";
import { ICON_NODES } from "../../src/ui/icon-library/nodes";
import type { CollabMemberInput, CollabMessage, CollabRun } from "../../src/lib/collab";

const screens = [["light", "en", 1280], ["dark", "zh-Hans", 390]] as const;
const source = { extension: "collab", id: "collab", name: "Collab", capabilities: ["send", "read", "pinned"] };
const group = { id: "room", name: "Release team", topic: "Prepare release notes", kind: "group", updated_at: AT };
const personal = { id: "demo:review", source: "demo", sessionKey: "review", provider: "demo", title: "Editor",
  unreadCount: 0, rankTimeMs: Date.parse(AT), canSend: true };
const newGroup = '[data-ui-placement="core/messages.new-collaboration"] button:visible';
const detailAction = '[data-collab-origin="detail"] button:visible';
const listAction = '[data-collab-origin="list"] button:visible';
const candidate = (key: string) => `label[data-collab-candidate="${key}"]`;
const selected = (key: string) => `[data-collab-selected="${key}"]`;
const personaKey = `persona:${MACHINE.id}/${MAIN_SESSION.session_id}`;
const codingKey = `coding:${MACHINE.id}/${AGENT_SESSION.session_id}`;
const personalKey = `ensemble:${personal.id}`;
const collabSettings = "/settings?tab=messaging#messages-collab";
const roomPath = "/messages/source/collab/room";
const card = {
  machine_id: "", session_id: "", tool_name: "collab_send", kind: "permission",
  private: true, always_honored: false, no_hand_back: true, decision_class: "in_person", outward_write: true,
  session_title: group.name,
  created_at: AT, expires_at: "2026-11-28T08:15:00Z",
};

for (const [theme, language, width] of screens) {
  test(`Messages creates a mixed collaboration group and follows addressed turns (${language}, ${theme})`, async ({ openApp, page }, info) => {
    test.slow();
    let enabled = false;
    const decisions: unknown[] = [];
    let lastRun: CollabRun | undefined;
    let members: CollabMemberInput[] = [];
    let run: CollabRun | undefined;
    const messages: CollabMessage[] = [];
    const writes: unknown[] = [];
    const sends: { text: string; mentions: { user_id: string }[]; client_id: string }[] = [];
    const rounds: unknown[] = [];
    const summaries: unknown[] = [];
    let push: ((msg: Record<string, unknown>) => void) | undefined;
    const shot = (name: string) => page.screenshot({ path: info.outputPath(name + ".png"), scale: "css" });

    await openApp({
      path: "/settings?tab=messaging#messages-entry", theme,
      storage: { "persona.language": language },
      onSocketMessage(_, send) { push = send; },
      apiOverride(path, req) {
        if (path.startsWith("/interactions/") && path.endsWith("/resolve") && req.method() === "POST") {
          decisions.push({ path, body: req.postDataJSON() });
          return { ok: true };
        }
        if (path === "/settings/collab") {
          if (req.method() === "PUT") {
            writes.push(req.postDataJSON());
            enabled = req.postDataJSON().enabled;
          }
          return { enabled, writable: true };
        }
        if (path === "/settings/collab/lark") return { enabled: false, template_group_id: "", requests: [], bindings: [], topics: 0 };
        if (path === "/messaging") return { sources: enabled ? [source] : [] };
        if (path === "/messaging/collab/status") return { configured: true, signed_in: true, connected: true };
        if (path === "/messaging/collab/conversations") return { conversations: members.length ? [group] : [] };
        if (path === "/sessions") return { sessions: [MAIN_SESSION, { ...AGENT_SESSION, state: "idle", status: "idle" }] };
        if (path === "/agents/sessions") return { sessions: [personal, { ...personal, id: "demo:readonly", title: "Read only", canSend: false }] };
        if (path === "/collab/groups" && req.method() === "GET") return { groups: members.length ? [group] : [] };
        if (path === "/collab/groups" || path === "/collab/groups/room") {
          if (req.method() === "POST") members = req.postDataJSON().members;
          return { group, members, runs: run ? [run] : lastRun ? [lastRun] : [], active_run: run, messages };
        }
        if (path === "/messaging/collab/conversations/room/messages" && req.method() === "POST") {
          sends.push(req.postDataJSON());
          run = { id: "run-1", group_id: group.id, status: "running", epoch: 1, current_round: 1, causal_hops: 0,
            policy: { mode: "linear" }, started_at: AT, updated_at: AT, pending_queue: ["implementer"],
            active_turn: { run_id: "run-1", epoch: 1, round: 1, turn_id: "one", speaker_id: "architect" } };
          messages.push({ id: "first", group_id: group.id, run_id: run.id, epoch: 1, revision: 1,
            sender_id: "owner", sender_name: "Owner", sender_kind: "human", kind: "statement",
            text: sends[0].text, created_at: AT, position: 1 });
          return { id: "first", client_id: sends[0].client_id };
        }
        if (path === "/collab/groups/room/roundtable") {
          rounds.push(req.postDataJSON());
          run = { ...lastRun!, id: "run-2", status: "running", stop_reason: undefined, pending_queue: [],
            policy: { mode: "roundtable", chair_id: "architect" }, roundtable_phase: "feedback_window" };
          return { run };
        }
        if (path === "/collab/groups/room/runs/run-2/summary" && req.method() === "POST") {
          summaries.push(req.postDataJSON());
          run = { ...run!, active_turn: { run_id: "run-2", epoch: 1, round: 1, turn_id: "close", speaker_id: "architect" } };
          return { accepted: true };
        }
      },
    });

    const home = page.locator('[data-settings-row="messages-entry"] [role="switch"]');
    const collab = page.locator('[data-settings-row="messages-collab"] [role="switch"]');
    const nav = page.locator('a[href="/messages"]:visible').first();
    await expect(home).not.toBeChecked();
    await expect(collab).not.toBeChecked();
    await expect(nav).toHaveCount(0);
    await home.click();
    await nav.click();
    await expect(page).toHaveURL(/\/messages$/);
    const originalViewport = page.viewportSize()!;
    await page.setViewportSize({ width, height: 844 });
    const create = page.locator(newGroup);
    await expectInsideViewport(create);
    await expect(create.locator("svg path")).toHaveAttribute("d", ICON_NODES.plus[0][1].d);
    await expect(create).not.toHaveAttribute("aria-haspopup", "dialog");
    await shot("setup");
    await expect(create).toHaveAccessibleName(/Set up collaboration groups|设置协作群/);
    await create.click();
    await expect(page).toHaveURL(url => url.pathname + url.search + url.hash === collabSettings);
    await expect(collab).not.toBeChecked();
    expect(writes).toEqual([]);
    await page.setViewportSize(originalViewport);
    await collab.click();
    await expect(page.locator('[data-messaging-source="collab"]')).toBeVisible();
    expect(writes).toEqual([{ enabled: true }]);
    await nav.click();

    await page.setViewportSize({ width, height: 844 });
    await expectInsideViewport(create);
    await expect(create.locator("svg path")).toHaveAttribute("d", ICON_NODES.plus[0][1].d);
    await expect(create).toHaveAttribute("aria-haspopup", "dialog");
    await expect(create).toHaveAccessibleName(/New collaboration group|新建协作群/);
    await shot("messages");
    await create.click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toHaveCount(1);
    expect(members).toHaveLength(0);
    expect(sends).toHaveLength(0);
    await dialog.getByRole("textbox").first().fill(group.name);
    await dialog.getByRole("textbox").nth(1).fill(group.topic);
    const role = (key: string) => dialog.locator(selected(key)).getByRole("combobox");
    for (const key of [personaKey, codingKey, personalKey]) await dialog.locator(candidate(key)).click();
    await expect(dialog.locator(candidate("ensemble:demo:readonly"))).toHaveCount(0);
    await expect(role(personalKey).locator('option[value="architect"]')).toBeDisabled();
    await role(personaKey).selectOption("architect");
    await expect(role(codingKey).locator('option[value="architect"]')).toBeDisabled();
    await role(codingKey).selectOption("implementer");
    await role(personalKey).selectOption("reviewer");
    await expectNoHorizontalOverflow(page, '[role="dialog"]');
    await shot("seats");
    await dialog.getByRole("button", { name: /^(Create|创建)$/ }).click();
    await expect(page).toHaveURL(new RegExp(roomPath + "$"));
    const fromRoom = page.locator(detailAction);
    await expectInsideViewport(fromRoom);
    await expect(fromRoom.locator("svg path")).toHaveAttribute("d", ICON_NODES.plus[0][1].d);
    await fromRoom.focus();
    await fromRoom.press("Enter");
    await expect(dialog).toBeVisible();
    await expect(dialog.locator("[data-collab-selected]")).toHaveCount(0);
    await dialog.getByRole("button", { name: /^(Cancel|取消)$/ }).click();
    await expect(dialog).not.toBeVisible();
    await expect(page).toHaveURL(new RegExp(roomPath + "$"));
    expect(members.map(m => m.binding)).toEqual([
      { endpoint_kind: "persona_conversation", conversation_id: MAIN_SESSION.session_id },
      { endpoint_kind: "coding_a2a", agent_ref: { machine: MACHINE.id, session: AGENT_SESSION.session_id } },
      { endpoint_kind: "ensemble_relay", conversation_id: personal.id },
    ]);
    expect(sends).toHaveLength(0);
    expect(rounds).toHaveLength(0);
    const chips = page.locator('[data-ui-placement="core/messages.collaboration-mentions"]');
    await chips.getByText(/@architect/).click();
    await chips.getByText(/@implementer/).click();
    const composer = page.locator("main textarea:visible");
    await expect(composer).toHaveValue("@architect @implementer ");
    await composer.press("End");
    await composer.pressSequentially("Check the notes");
    await composer.press("Enter");
    const active = page.getByTestId("collab-active-run");
    await expect(active).toContainText(members[0].display_name);

    expect(sends).toHaveLength(1);
    expect(sends[0].client_id).toBeTruthy();
    expect(sends[0].mentions.map(m => m.user_id)).toEqual(["architect", "implementer"]);
    expect(sends[0].text).toBe("@architect @implementer Check the notes");

    // Only the hub can supply an answer. Deliver each change over the product's messaging socket.
    await expect.poll(() => Boolean(push)).toBe(true);
    for (const [index, answer] of ["Outline ready", "Notes checked"].entries()) {
      const m = members[index];
      const id = "approve-" + index;
      const permit = { ...run?.active_turn, group_id: group.id };
      const approval = { ...card, id, summary: group.name + " · " + m.display_name,
        tool_input: { permit, target: m.binding, text: sends[0].text },
        message_preview: { target_name: m.display_name, body: sends[0].text } };
      // A card from another group with the same speaker must never open here.
      push!({ type: "interaction", interaction: { ...approval, id: "unrelated-" + index,
        tool_input: { ...approval.tool_input, permit: { ...permit, group_id: "other" } } } });
      push!({ type: "interaction", interaction: approval });
      const link = active.getByRole("link");
      await expect(link).toHaveAttribute("href", "/requests/" + id);
      if (index === 0) await shot("working");
      await link.click();
      const request = page.locator(`[data-card="${id}"]`);
      await expect(request).toContainText(group.name);
      await expect(request).toContainText(m.display_name);
      await expect(request).toContainText(sends[0].text);
      await request.getByRole("button", { name: /^(Allow|允许)$/ }).click();
      const confirm = request.getByRole("button", { name: /^(Confirm approval|确认允许)$/ });
      await expect(confirm).toBeVisible();
      expect(decisions).toHaveLength(index);
      if (index === 0) await shot("confirm");
      await confirm.click();
      await expect.poll(() => decisions.length).toBe(index + 1);
      expect(decisions[index]).toEqual({ path: "/interactions/" + id + "/resolve", body: { allow: true } });
      await page.goBack();
      await expect(active).toContainText(m.display_name);
      messages.push({ id: m.participant_id, group_id: group.id, run_id: "run-1", epoch: 1, revision: 1,
        sender_id: m.participant_id, sender_name: m.display_name, sender_kind: m.kind,
        kind: "statement", text: answer, created_at: AT, position: index + 2 });
      if (run && index === 1) lastRun = { ...run, active_turn: undefined, status: "stopped", stop_reason: "completed" };
      run = index === 0 && run?.active_turn ? { ...run, pending_queue: [],
        active_turn: { ...run.active_turn, turn_id: "two", speaker_id: "implementer" } } : undefined;
      push!({ type: "messaging", source: "collab", conversations: [group.id] });
      const row = page.getByTestId("collab-msg-" + m.participant_id);
      await expect(row).toContainText(m.display_name);
      await expect(row).toContainText(answer);
      if (index === 0) await expect(active).toContainText(members[1].display_name);
    }
    await expect(active).toHaveCount(0);
    await expect(page.getByTestId("collab-last-run")).toContainText(/Done|已完成/);
    await expectNoHorizontalOverflow(page, "[data-app-shell] > main");
    await shot("answers");
    await page.getByRole("button", { name: /^(Roundtable|圆桌)$/ }).click();
    expect(rounds).toEqual([]);
    await page.getByRole("button", { name: /^(Start|开始)$/ }).click();
    await expect.poll(() => rounds).toEqual([{ topic: group.topic }]);
    const summary = page.getByRole("button", { name: /Ask chair to summarize|请主持人总结/ });
    await expect(summary).toBeVisible();
    expect(summaries).toEqual([]);
    await summary.click();
    await expect(summary).toHaveCount(0);
    await expect(active).toContainText(members[0].display_name);
    expect(summaries).toEqual([{}]);
    expect(decisions).toHaveLength(2);
    expect(sends).toHaveLength(1);
    // An asynchronous dispatch failure must not be presented as a successful answer.
    lastRun = { ...run!, active_turn: undefined, status: "stopped", stop_reason: "dispatch_interrupted" };
    run = undefined;
    push!({ type: "messaging", source: "collab", conversations: [group.id] });
    await expect(page.getByTestId("collab-last-run")).toContainText(/Interrupted|中断/);
    await expect(page.getByTestId("collab-msg-implementer")).toHaveCount(1);
  });

  test(`An Agent chat starts a separate peer group with explicit mentions (${language}, ${theme})`, async ({ openApp, page }, info) => {
    const privateText = "Keep these notes in this chat";
    const created: { name: string; members: CollabMemberInput[] }[] = [];
    const sent: unknown[] = [];
    const relayed: unknown[] = [];
    const messages: CollabMessage[] = [];
    await openApp({
      path: "/messages", theme, viewport: { width, height: 844 },
      storage: { "persona.language": language, "messages.home": "1" },
      apiOverride(path, req) {
        if (path === "/messaging") return { sources: [source] };
        if (path === "/messaging/collab/status") return { configured: true, signed_in: true, connected: true };
        if (path === "/messaging/collab/conversations") return { conversations: created.length ? [group] : [] };
        if (path === "/sessions") return { sessions: [MAIN_SESSION, { ...AGENT_SESSION, state: "idle", status: "idle" }] };
        if (path === "/agents/sessions") return { sessions: [personal] };
        if (path === `/agents/sessions/${encodeURIComponent(personal.id)}/messages` && req.method() === "GET") {
          return { session: personal, hasMore: false, messages: [{ externalId: "dm", role: "user", position: 1,
            createTimeMs: Date.parse(AT), blocks: [{ type: "text", text: privateText }] }] };
        }
        if (path === "/collab/groups" && req.method() === "GET") return { groups: created.length ? [group] : [] };
        if (path === "/collab/groups" || path === "/collab/groups/room") {
          if (req.method() === "POST") created.push(req.postDataJSON());
          return { group: { ...group, epoch: 1 }, members: created[0]?.members ?? [], runs: [], messages };
        }
        if (path === "/collab/groups/room/messages/relay/relay" && req.method() === "POST") {
          relayed.push(req.postDataJSON());
          return { sent: true, duplicate: false };
        }
        if (path.endsWith("/messages") && req.method() === "POST") {
          const body = req.postDataJSON();
          sent.push({ path, body });
          if (body.mentions?.[0]?.user_id === "member2") {
            const member = created[0].members[1];
            messages.push({ id: "relay", kind: "relay_draft", group_id: group.id, epoch: 1, position: 1, revision: 1,
              sender_id: member.participant_id, sender_kind: member.kind, sender_name: member.display_name, text: body.text, created_at: AT });
          }
          return { id: "first", client_id: req.postDataJSON().client_id };
        }
      },
    });

    await expect(page.locator(listAction)).toHaveCount(1);
    await page.locator(listAction).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await expect(page.getByRole("dialog").locator("[data-collab-selected]")).toHaveCount(0);
    await page.getByRole("dialog").getByRole("button", { name: /^(Cancel|取消)$/ }).click();
    await expect(page.getByRole("dialog")).not.toBeVisible();
    await page.locator(`[data-chat="agent:${personal.id}"]`).click();
    await expect(page.getByText(privateText)).toBeVisible();
    const create = page.locator(detailAction);
    const dialog = page.getByRole("dialog");
    await expect(create).toHaveCount(1);
    await expectInsideViewport(create);
    // The same toolbar placement follows the active conversation on both form factors.
    await expect(page.locator("header").locator(detailAction)).toBeVisible();
    await expect(page.locator(listAction)).toHaveCount(0);
    await expect(page.locator(newGroup)).toHaveCount(1);
    await page.screenshot({ path: info.outputPath("agent-detail.png"), scale: "css" });
    await create.click();
    const current = dialog.locator(selected(personalKey));
    const name = dialog.getByRole("textbox").first();
    const search = dialog.getByRole("searchbox");
    await expect(current.getByRole("combobox")).toHaveValue("");
    await expect(dialog.locator(candidate(personalKey)).getByRole("checkbox")).toBeChecked();
    await current.getByRole("combobox").selectOption("implementer");
    await name.fill("Discarded draft");
    await search.fill("split panel");
    await expect(dialog.locator(candidate(personalKey))).toHaveCount(0);
    await dialog.locator(candidate(codingKey)).click();
    await expect(dialog.locator("[data-collab-selected]")).toHaveCount(2);
    await dialog.getByRole("button", { name: /^(Cancel|取消)$/ }).click();
    await expect(dialog).not.toBeVisible();
    await expect(page.getByText(privateText)).toBeVisible();
    expect(created).toEqual([]);
    expect(sent).toEqual([]);

    // Reopening restores only the eligible chat, with no private content or role assignments.
    await create.click();
    await expect(name).toHaveValue("");
    await expect(search).toHaveValue("");
    await expect(dialog.locator("[data-collab-selected]")).toHaveCount(1);
    await expect(current.getByRole("combobox")).toHaveValue("");
    await current.getByRole("button").click();
    await expect(dialog.locator(candidate(personalKey)).getByRole("checkbox")).not.toBeChecked();
    await name.fill(group.name);
    const submit = dialog.getByRole("button", { name: /^(Create|创建)$/ });
    await expect(submit).toBeDisabled();
    for (const key of [codingKey, personalKey]) await dialog.locator(candidate(key)).click();
    await expectNoHorizontalOverflow(page, '[role="dialog"]');
    await page.screenshot({ path: info.outputPath("peers.png"), scale: "css" });
    await submit.click();
    await expect(page).toHaveURL(new RegExp(roomPath + "$"));
    expect(created).toHaveLength(1);
    expect(JSON.stringify(created)).not.toContain(privateText);
    expect(created[0].members).toMatchObject([
      { participant_id: "member1", role: "member", kind: "coding_agent", display_name: AGENT_SESSION.title },
      { participant_id: "member2", role: "member", kind: "personal_agent", binding: { conversation_id: personal.id } },
    ]);
    await expect(page.getByRole("button", { name: /^(Roundtable|圆桌)$/ })).toBeDisabled();
    expect(sent).toEqual([]);
    await page.locator('[data-ui-placement="core/messages.collaboration-mentions"]').getByText(/@member1/).click();
    const composer = page.locator("main textarea:visible");
    await expect(composer).toHaveValue("@member1 ");
    await composer.press("End");
    await composer.pressSequentially("Check layout");
    await composer.press("Enter");
    await expect.poll(() => sent).toMatchObject([{
      path: "/messaging/collab/conversations/room/messages",
      body: { text: "@member1 Check layout", mentions: [{ user_id: "member1" }] },
    }]);

    // The owner reviews an empty field. Only the text they explicitly enter is handed to Ensemble.
    await expect(composer).toHaveValue("");
    await page.locator('[data-ui-placement="core/messages.collaboration-mentions"]').getByText(/@member2/).click();
    await composer.press("End");
    await composer.pressSequentially("Review this draft");
    await composer.press("Enter");
    const relay = page.getByTestId("collab-msg-relay");
    await relay.getByRole("button").click();
    await expect(relay.locator("form p")).toContainText(personal.title);
    await expect(relay).not.toContainText(personal.id);
    await expect(relay.getByRole("textbox")).toHaveValue("");
    expect(relayed).toEqual([]);
    await relay.getByRole("textbox").fill("Check the public headline");
    await page.screenshot({ path: info.outputPath("relay.png"), scale: "css" });
    await relay.getByRole("button", { name: /^(Send summary|发送摘要)$/ }).click();
    await expect(relay.getByRole("link")).toBeVisible();
    await expect(relay.getByRole("link")).toHaveAttribute("href", "/messages/agent/" + encodeURIComponent(personal.id));
    expect(relayed).toEqual([{ text: "Check the public headline" }]);
    await expect(page.getByText(privateText)).toHaveCount(0);
    await relay.getByRole("link").click();
    await expect(page.getByText(privateText)).toBeVisible();
    expect(sent).toHaveLength(2);
    expect(relayed).toHaveLength(1);
  });
}

for (const [theme, language, width] of screens) {
  test(`Feishu requires distinct request, summary and revocation decisions (${language}, ${theme})`, async ({ openApp, page }, info) => {
    test.slow();
    const target = { chat_id: "demo-chat", root_id: "demo-topic", mode: "topic" };
    const request = { ...target, id: "request-1", topic: group.topic, members: ["Architect", "Implementer"] };
    const summary = { id: "summary-1", text: "Release notes reviewed." };
    const binding = { ...target, id: "binding-1", group_id: group.id };
    const changes: unknown[] = [];
    const shot = (name: string) => page.screenshot({ path: info.outputPath(name + ".png"), scale: "css" });
    await openApp({
      path: collabSettings, theme, viewport: { width, height: 844 },
      storage: { "persona.language": language },
      apiOverride(path, req) {
        if (path === "/settings/collab") return { enabled: true, writable: true };
        if (path === "/messaging") return { sources: [source] };
        if (path === "/collab/groups") return { groups: [group] };
        if (path !== "/settings/collab/lark") return;
        if (req.method() === "PUT") changes.push(req.postDataJSON());
        const step = changes.length;
        return { enabled: step >= 2, template_group_id: step ? group.id : "",
          topics: step === 3 || step === 4 ? 1 : 0, requests: step === 2 ? [request] : [],
          bindings: step === 3 ? [{ ...binding, summary }] : step === 4 ? [binding] : [] };
      },
    });
    const toggle = page.locator('[data-settings-row="messages-collab-lark"] [role="switch"]');
    await expect(toggle).toBeDisabled();
    await expect(toggle).not.toBeChecked();
    await page.locator('[data-settings-row="messages-collab-lark-template"] select').selectOption(group.id);
    await toggle.click();
    await expect(toggle).toBeChecked();
    const review = page.getByRole("button", { name: /Review request|审阅请求/ });
    await review.scrollIntoViewIfNeeded();
    await shot("feishu");
    await review.click();
    const dialog = page.getByRole("dialog");
    for (const text of [target.chat_id, target.root_id, request.topic, ...request.members]) await expect(dialog).toContainText(text);
    expect(changes).toEqual([{ template_group_id: group.id }, { enable_requests: true, template_group_id: group.id }]);
    await shot("request");
    await dialog.getByRole("button", { name: /Approve and start|批准并开始/ }).click();
    await page.getByRole("button", { name: /Review summary|审阅摘要/ }).click();
    await expect(dialog).toContainText(target.root_id);
    await expect(dialog).toContainText(summary.text);
    expect(changes.slice(2)).toEqual([{ approve_request: request.id }]);
    await shot("summary");
    await dialog.getByRole("button", { name: /Send summary|发送摘要/ }).click();
    await expect(dialog).toHaveCount(0);
    await page.getByRole("button", { name: /Revoke access…|撤销授权…/ }).click();
    await expect(dialog).toContainText(target.chat_id);
    await expect(dialog).toContainText(target.root_id);
    await expectNoHorizontalOverflow(page, '[role="dialog"]');
    await shot("revoke");
    await dialog.getByRole("button", { name: /^(Revoke access|撤销授权)$/ }).click();
    await expect(dialog).toHaveCount(0);
    await expect(page.getByText(target.root_id, { exact: false })).toHaveCount(0);
    expect(changes.slice(3)).toEqual([{ share_summary: summary.id }, { revoke_binding: binding.id }]);
  });
}
