import { useLayoutEffect, useState } from "react";
import { widthBucket } from "./height-cache";

/** The chat column's width bucket (64 px steps), updated on resize without re-rendering when the bucket holds. */
export function useWidthBucket(scroller: HTMLElement | null): number {
  const read = () => widthBucket(scroller?.clientWidth || (typeof window !== "undefined" ? window.innerWidth : 0) || 1024);
  const [bucket, setBucket] = useState(read);
  useLayoutEffect(() => {
    if (!scroller) return;
    const update = () => setBucket(read());
    update();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(update);
    ro.observe(scroller);
    return () => ro.disconnect();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scroller]);
  return bucket;
}
