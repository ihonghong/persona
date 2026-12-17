import { activityOf } from "./format";
import { usageLimitLabel } from "./usage-limit";
import type { Session } from "./types";

/** Unread as the rows draw it: a turn a usage limit stopped is drawn seen (it goes on by itself once the limit resets).
 *  A folded Persona chats or Recent heading counts the chats it hides that are (#13425). Just finished is not counted
 *  there, as in the Agents list's folded tally (docs/protocol/agent-states.md "Just finished"). */
export function unreadShown(s: Session): boolean {
  return activityOf(s) === "unread" && !usageLimitLabel(s);
}
