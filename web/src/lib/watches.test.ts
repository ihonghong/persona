import { beforeEach, describe, expect, it } from "vitest";
import { formatList, initI18n, t } from "../i18n";
import { watchMatchLine, type ExternalWatchView } from "./watches";

function watch(partial: Partial<ExternalWatchView>): ExternalWatchView {
  return {
    id: "watch_1",
    title: "Review watch",
    source: "github",
    on_match: "wake",
    one_shot: false,
    status: "active",
    trigger_count: 0,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...partial,
  };
}

describe("watchMatchLine kinds", () => {
  it("shows the structured event kinds alongside the source", () => {
    const line = watchMatchLine(watch({ kinds: ["review_requested", "comment"] }));
    expect(line).toContain("review_requested");
    expect(line).toContain("comment");
  });

  it("keeps kinds combined with other filters", () => {
    const line = watchMatchLine(watch({ kinds: ["review_requested"], keywords: ["billing"] }));
    expect(line).toContain("review_requested");
    expect(line).toContain("billing");
  });

  it("falls back to the server summary when no local filter is known", () => {
    const line = watchMatchLine(watch({ match_summary: "GitHub · Any new update" }));
    expect(line).toBe("GitHub · Any new update");
  });
});

describe("watchMatchLine mentions", () => {
  beforeEach(async () => {
    await initI18n("en");
  });

  it("shows the hub's mention labels as given", () => {
    const line = watchMatchLine(
      watch({ source_label: "Lark chat", keywords: ["billing"], mentions: ["@me", "direct messages"] }),
    );
    expect(line).toBe(
      [
        "Lark chat",
        t("assistant-watches.match_keywords", { value: formatList(["billing"]) }),
        t("assistant-watches.match_mentions", { value: formatList(["@me", "direct messages"]) }),
      ].join(" · "),
    );
    expect(line).not.toContain("@direct messages");
  });
});
