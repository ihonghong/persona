import { beforeEach, describe, expect, it } from "vitest";
import { forgetMeasuredHeights, heightCacheKey, getMeasuredHeight, measuredHeightCount, setMeasuredHeight, widthBucket } from "./height-cache";

beforeEach(() => forgetMeasuredHeights());

describe("measured segment heights", () => {
  it("keys by session, segment identity, width bucket and fold state", () => {
    const base = { sessionKey: "mac/s1", segmentIdentity: "u1#0", widthBucket: 20, foldState: "" };
    setMeasuredHeight(heightCacheKey(base), 321);
    expect(getMeasuredHeight(heightCacheKey(base))).toBe(321);
    for (const variant of [
      { ...base, sessionKey: "mac/s2" },
      { ...base, segmentIdentity: "u2#0" },
      { ...base, widthBucket: 6 },
      { ...base, foldState: "expanded" },
    ]) {
      expect(getMeasuredHeight(heightCacheKey(variant))).toBeUndefined();
    }
    // the string key is unambiguous across the tuple
    expect(heightCacheKey(base)).not.toBe(heightCacheKey({ ...base, segmentIdentity: "u1#0|20" }));
  });

  it("buckets widths in 64 px steps and keeps unknown widths at 0", () => {
    expect(widthBucket(0)).toBe(0);
    expect(widthBucket(Number.NaN)).toBe(0);
    expect(widthBucket(383)).toBe(widthBucket(384));
    expect(widthBucket(384)).not.toBe(widthBucket(448));
  });

  it("preserves fractional heights, ignores empty values and evicts the least recently used", () => {
    setMeasuredHeight("a", 100.26);
    expect(getMeasuredHeight("a")).toBe(100.26);
    setMeasuredHeight("b", 0);
    setMeasuredHeight("b", -3);
    expect(getMeasuredHeight("b")).toBeUndefined();
    // touch `a` so `c` is the oldest after the cache exceeds its bound
    getMeasuredHeight("a");
    for (let i = 0; i < 4_100; i++) setMeasuredHeight(`k${i}`, 10 + i);
    expect(measuredHeightCount()).toBeLessThanOrEqual(4_000);
    expect(getMeasuredHeight("a")).toBeUndefined();
  });
});
