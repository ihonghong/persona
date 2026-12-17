// The first screen's part of an incoming urgent call (#20818's web side, docs/web/web.md "Incoming calls"): this page
// declared urgent_call_ring (lib/api.ts CLIENT_FEATURES), so the hub counts it when a call rings with the computers on,
// and the manager says so (urgent_call, state ringing). The host only waits for that, or for a call notification's
// ?call=<id>, and loads the card (IncomingCall.tsx) then.
import { Suspense, useEffect, useState } from "react";
import { lazyPage } from "../../lib/lazy-page";
import { onHubEvent } from "../../lib/store";
import type { IncomingCallView } from "./IncomingCall";

const IncomingCall = lazyPage(() => import("./IncomingCall").then((m) => m.IncomingCall));
const UrgentCallFallback = lazyPage(() => import("./UrgentCallFallback").then((m) => m.UrgentCallFallback));

/** The call a notification's click opened (?call=<id>), taken out of the address. */
function linked(): string | null {
  const u = new URL(location.href);
  const id = u.searchParams.get("call");
  if (id) {
    u.searchParams.delete("call");
    history.replaceState(history.state, "", u);
  }
  return id;
}

export function IncomingCallHost() {
  const [id, setId] = useState(linked);
  const [fallbackCall, setFallbackCall] = useState<IncomingCallView | null>(null);
  useEffect(() => onHubEvent("urgent_call", (m) => m.state === "ringing" && typeof m.id === "string" && setId(m.id)), []);
  return (
    <>
      {id && (
        <Suspense fallback={null}>
          <IncomingCall key={id} id={id} onGone={() => setId(null)} onFallback={(c) => setFallbackCall(c)} />
        </Suspense>
      )}
      {fallbackCall && (
        <Suspense fallback={null}>
          <UrgentCallFallback key={fallbackCall.id} call={fallbackCall} onDone={() => setFallbackCall(null)} />
        </Suspense>
      )}
    </>
  );
}
