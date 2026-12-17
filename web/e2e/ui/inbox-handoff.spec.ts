import { join } from "node:path";
import { expectInsideViewport, expectNoHorizontalOverflow, expectSingleLineButtons } from "./fixtures/assertions";
import { AT, MACHINE, MAIN_ID, expect, test, type MockInboxItem } from "./fixtures/mock-hub";

const item: MockInboxItem = {
  id: "mail-1", source: "mail", kind: "mail", account: "acc1", account_name: "Community mail",
  title: "Community newsletter draft", preview: "The June newsletter is ready for review. Please check the event dates before we send it.",
  count: 1, updated_at: AT, tier: "action", version: "v-mail-1",
};

// Seven destinations keep a real overflow: #33496 shows five per group in the desktop menu and the phone half-sheet,
// with More revealing the rest.
const conversations = ["Release planning", "Design review", "Community ideas", "Newsletter planning", "Event schedule", "Archive alpha", "Archive beta"].map((title, i) => ({
  machine_id: MACHINE.id, session_id: `conversation-${i + 1}`, title, active_at: `2026-11-${28 - i}T08:00:00Z`,
}));

for (const { size, width, mobile } of [
  { size: "desktop", width: 1280, mobile: false },
  { size: "mobile", width: 360, mobile: true },
]) {
  test.describe(size, () => {
    test.use({ hasTouch: mobile, isMobile: mobile, deviceScaleFactor: 1 });

    for (const theme of ["light", "dark"] as const) {
      for (const textSize of ["standard", "large"] as const) {
        test(`${theme}, ${textSize} text, existing Persona conversations`, async ({ openApp, page }) => {
          if (textSize === "large") await page.addInitScript(() => localStorage.setItem("persona.text-size", "large"));
          const shots = process.env.PERSONA_INBOX_HANDOFF_CONVERSATION_SHOTS;
          const shotGroup = textSize === "large" ? `${size}-${theme}-large` : `${size}-${theme}`;
          const shot = async (state: string) => {
            if (shots) await page.screenshot({ path: join(shots, `${shotGroup}-${state}.png`) });
          };
          const writes: { path: string; body: Record<string, unknown> }[] = [];
          // #33496 loads the full conversation list (handoff_conversations=all) when the picker opens and pages the
          // first five rows client-side; "More" expands the rest without another request.
          let allReads = 0;
          await openApp({ theme, viewport: { width, height: 800 }, path: "/inbox", inboxItems: [item] });
          await page.route((url) => url.pathname.endsWith(`/api/v1/inbox/${item.id}`), (route) => {
            const all = new URL(route.request().url()).searchParams.get("handoff_conversations") === "all";
            if (all) allReads++;
            return route.fulfill({ json: { ...item, handoff: {
              presets: [{ id: "background", title: "Look into it", ask: "Check the event dates." }], targets: [], more: 0,
              conversations: all ? conversations : conversations.slice(0, 3), more_conversations: all ? 0 : conversations.length - 3,
            } } });
          });
          // A current hub takes the hand-off on its queue route and answers with the turn's receipt (#22192); the
          // older two-write route (the message, then the handoff record) is recorded too, so falling back to it fails.
          await page.route(/\/api\/v1\/(?:sessions\/[^/]+\/conversation-[^/]+\/messages|inbox\/mail-1\/handoff(?:\/queue)?)$/, (route) => {
            const path = new URL(route.request().url()).pathname;
            if (route.request().method() !== "POST") return route.fulfill({ json: {} });
            const body = route.request().postDataJSON();
            writes.push({ path, body });
            if (!path.endsWith("/handoff/queue")) return route.fulfill({ json: {} });
            return route.fulfill({ json: { operation_id: body.client_id, state: "done", session: body.session } });
          });
          await page.locator(`[data-item="${item.id}"] a`).click();
          if (textSize === "large") await expect(page.locator("html")).toHaveAttribute("data-text-size", "large");
          const target = page.locator("[data-handoff-target]");
          await expect(target).toHaveAccessibleName("Hand to: Main chat");
          await target.click();
          // #33496 shows up to five conversations per group: desktop keeps the menu's menuitemradio rows, the phone
          // opens a half-height sheet whose embedded rows are plain radios.
          const choiceRole = mobile ? "radio" : "menuitemradio";
          const topChoice = page.getByRole(choiceRole, { name: "Release planning", exact: true });
          await expect(topChoice).toBeVisible();
          await expect(page.getByRole(choiceRole, { name: "Design review", exact: true })).toBeVisible();
          await expect(page.getByRole(choiceRole, { name: "Community ideas", exact: true })).toBeVisible();
          await expect(page.getByRole(choiceRole, { name: "Event schedule", exact: true })).toBeVisible();
          // Opening the picker already fetched the full list once; More expands the remaining rows locally.
          await expect.poll(() => allReads).toBe(1);
          if (mobile) {
            await expect(page.locator("[data-handoff-sheet]")).toHaveAttribute("data-handoff-sheet", "half");
            expect((await topChoice.boundingBox())!.height).toBeGreaterThanOrEqual(44);
          }
          await shot("menu");

          const more = mobile
            ? page.locator("[data-handoff-sheet]").getByRole("button", { name: "More conversations…", exact: true })
            : page.getByRole("menuitem", { name: "More conversations…", exact: true });
          await more.click();
          // More turns the sheet into its full search view on phones and swaps the desktop menu to the overflow rows.
          if (mobile) await expect(page.locator("[data-handoff-sheet]")).toHaveAttribute("data-handoff-sheet", "full");
          const extra = page.getByRole(choiceRole, { name: "Archive beta", exact: true });
          await expect(extra).toBeVisible();
          await expectInsideViewport(extra);
          expect(allReads).toBe(1);
          await shot("overflow");
          await extra.click();
          await expect(target).toHaveAccessibleName("Hand to: Archive beta");

          await page.getByRole("button", { name: "More", exact: true }).last().click();
          await page.getByRole("menuitem", { name: "Hand to AI…", exact: true }).click();
          const dialog = page.getByRole("dialog", { name: "Hand to AI" });
          await expect(dialog).toBeVisible();
          if (mobile) {
            // The phone dialog folds its destinations into the same half sheet; open it before choosing.
            await dialog.locator("[data-handoff-destination]").click();
          }
          // Newsletter planning is inside the first five now, so it is a direct row (the dialog rows are radios;
          // on a phone the sheet is portaled outside the dialog).
          const newsletter = mobile
            ? page.locator("[data-handoff-sheet]").getByRole("radio", { name: "Newsletter planning", exact: true })
            : dialog.getByRole("radio", { name: "Newsletter planning", exact: true });
          await expect(newsletter).toHaveAttribute("aria-checked", "false");
          await newsletter.click();
          if (mobile) {
            // Choosing a row dismisses the phone sheet; the dialog's destination field keeps the choice.
            await expect(page.locator("[data-handoff-sheet]")).toBeHidden();
            await expect(dialog.locator("[data-handoff-destination]")).toHaveText("Hand to Newsletter planning");
          } else {
            await expect(newsletter).toHaveAttribute("aria-checked", "true");
            await expectInsideViewport(newsletter);
          }
          await expectNoHorizontalOverflow(page, '[role="dialog"]');
          await shot("dialog");

          // Send closes the dialog and opens the chosen conversation once the hub has accepted the turn (#22192),
          // instead of a "Handed to" toast with View.
          await dialog.getByRole("button", { name: "Send", exact: true }).click();
          await expect(dialog).toBeHidden();
          await expect(page).toHaveURL(/\/persona\/conversation-4\?machine=demo$/);
          expect(writes.map((r) => r.path)).toEqual(["/api/v1/inbox/mail-1/handoff/queue"]);
          expect(writes[0].body.text).toContain("Check the event dates.");
          expect(writes[0].body).toMatchObject({ title: "Newsletter planning", session: { machine_id: MACHINE.id, session_id: "conversation-4" } });
          await shot("sent");
        });

        test(`${theme}, ${textSize} text`, async ({ openApp, page }) => {
          if (textSize === "large") await page.addInitScript(() => localStorage.setItem("persona.text-size", "large"));
          const shots = process.env.PERSONA_INBOX_HANDOFF_SHOTS;
          await openApp({ theme, viewport: { width, height: 800 }, path: "/inbox", inboxItems: [item], reducedMotion: mobile ? "reduce" : "no-preference" });
          await page.route(`**/api/v1/inbox/${item.id}`, (route) => route.fulfill({ json: item }));
          await page.locator(`[data-item="${item.id}"] a`).click();

          const bar = page.locator("[data-handoff-bar]");
          const composer = bar.locator("[data-handoff-composer]");
          const target = composer.locator("[data-handoff-target]");
          const field = composer.locator("[data-handoff-field]");
          const send = composer.getByRole("button", { name: "Send", exact: true });
          const quick = bar.getByRole("group", { name: "Quick AI actions" });
          const draft = bar.getByRole("button", { name: "Draft reply" });
          if (textSize === "large") await expect(page.locator("html")).toHaveAttribute("data-text-size", "large");
          await expect(target).toHaveAccessibleName("Hand to: Main chat");
          await expect(quick.getByRole("button")).toHaveCount(3);
          await expect(quick.getByRole("button", { name: "Draft reply" })).toHaveCount(0);
          await field.fill("Check the event dates.");

          for (const control of [target, field, send, draft, ...await quick.getByRole("button").all()]) {
            await expectInsideViewport(control);
            if (mobile) {
              const box = (await control.boundingBox())!;
              expect(box.width).toBeGreaterThanOrEqual(44);
              expect(box.height).toBeGreaterThanOrEqual(44);
            }
          }
          const targetBox = (await target.boundingBox())!;
          const fieldBox = (await field.boundingBox())!;
          const sendBox = (await send.boundingBox())!;
          const quickBox = (await quick.boundingBox())!;
          expect(targetBox.y + targetBox.height).toBeLessThan(fieldBox.y);
          expect(fieldBox.x + fieldBox.width).toBeLessThanOrEqual(sendBox.x);
          expect(fieldBox.y + fieldBox.height).toBeLessThan(quickBox.y);
          await expectNoHorizontalOverflow(page, '[data-handoff-bar], [data-handoff-composer], [data-handoff-bar] [role="group"]');
          await expectSingleLineButtons(bar);

          if (textSize === "standard") {
            await target.click();
            await expect(target).toHaveAttribute("aria-expanded", "true");
            if (mobile) {
              // The phone picker is the half-height sheet with embedded radios, not the desktop menu.
              await expect(page.locator("[data-handoff-sheet]")).toHaveAttribute("data-handoff-sheet", "half");
              await expect(page.getByRole("radio", { name: "Main chat", exact: true })).toHaveAttribute("aria-checked", "true");
              await page.getByRole("radio", { name: "New chat", exact: true }).click();
              await expect(page.locator("[data-handoff-sheet]")).toBeHidden();
            } else {
              await expect(page.getByRole("menuitemradio", { name: "Main chat" })).toHaveAttribute("aria-checked", "true");
              await page.getByRole("menuitemradio", { name: "New chat" }).click();
              await expect(page.getByRole("menu")).toBeHidden();
            }
            await expect(target).toHaveAccessibleName("Hand to: New chat");
            await target.blur();
            if (shots) await page.screenshot({ path: join(shots, `${size}-${theme}-layout.png`) });
            await quick.getByRole("button", { name: "Look into it" }).click();
            const queued = page.locator('[data-handoff-toast="queued"]');
            await expect(queued).toContainText("Handing to New chat: Look into it");
            await queued.getByRole("button", { name: "Undo" }).click();
            await expect(queued).toHaveCount(0);
            return;
          }

          let finish!: () => void;
          const handoffResponse = new Promise<void>((resolve) => { finish = resolve; });
          // the hub's receipt for the queued hand-off (#22192), held back so the sending toast can be looked at
          await page.route(`**/api/v1/inbox/${item.id}/handoff/queue`, async (route) => {
            const body = route.request().postDataJSON();
            await handoffResponse;
            await route.fulfill({ json: { operation_id: body.client_id, state: "done", session: { machine_id: MACHINE.id, session_id: MAIN_ID } } });
          });
          try {
            await send.click();
            await expect(page.locator('[data-handoff-toast="queued"]')).toContainText("Handing to Main chat: Check the event dates.");
            const sending = page.locator('[data-handoff-toast="sending"]');
            const spinner = sending.locator(".busy-motion");
            await expectInsideViewport(sending);
            await expect(sending).toHaveCSS("opacity", "1");
            const toastBox = (await sending.boundingBox())!;
            expect(toastBox.y + toastBox.height).toBeLessThan((await bar.boundingBox())!.y);
            await expect(sending).toHaveText("Handing to Main chat…");
            await expect(spinner).toBeVisible();
            await expect(spinner).toHaveAttribute("aria-hidden", "true");
            await expect(spinner).toHaveCSS("border-top-color", await sending.evaluate((el) => getComputedStyle(el).color));
            await expect(spinner).toHaveCSS("animation-duration", mobile ? "240s" : "70s");
            await expect(quick.getByRole("button").first()).toBeDisabled();
            await expect(draft).toBeEnabled();
            if (shots) await page.screenshot({ path: join(shots, `${size}-${theme}-sending.png`) });
          } finally {
            finish();
          }
          await expect(page.locator('[data-handoff-toast="sent"]')).toContainText("Handed to Main chat");
        });
      }
    }
  });
}
