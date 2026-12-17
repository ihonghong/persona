// Package triagepace decides when the Inbox asks the triage model (the inbox.triage purpose) about an item again, so
// it asks less often without delaying what is aimed at the owner (docs/assistant/inbox.md "AI triage", Triage pacing).
//
//   - An item the model already sorted waits a cooldown (inbox.triage_cooldown_minutes, 10 by default; 0 turns the
//     pacing off) from its last committed sort before new activity is sorted again. A direct message, an @ of the
//     owner (a Lark one counts as seen only once a committed sort was shown it: Saw), a line naming the owner or an
//     alias (NFKC, case-folded), a reply to or under the owner's own message (following a chain of replies) and a
//     message a policy of the owner's puts in "Needs you" are sorted at once; they are looked for in every line since
//     the last sort, read both as edited in place and as a window that scrolled (Book keeps which lines it covered). A
//     group chat's FYI or noise by its own rules, with none of these and no @all, keeps the item's grade by rule, unless
//     the item is in "Needs you" or under rules of the owner's own, a policy of theirs included (those wait the
//     cooldown and are sorted).
//   - The recheck of open "Needs you" items for being handled elsewhere runs every inbox.recheck_minutes (60 by
//     default), and asks the model only when what came after concerns the owner (inboxcontext.SettleConcernsOwner) or
//     was not read by the group's grouping model (Book.ModelRead, per conversation, moving only forward; a batch whose
//     events could not all be written counts as one the rules related).
//   - Failed asks back off exponentially with a cap: the rule-tiered retries, and (with some jitter) the new items held
//     back from admission and the external routing events, each stage of a route on its own run; a success of that
//     stage, each delivery included, ends it.
//
// Book is the memory of all of these, bounded and in memory only: a restarted hub asks once more and starts again.
// Triage only decides; what a pass learns about an item is committed (Sort, Keep, Admitted) once the item's row is
// saved, so a change whose row failed and was undone leaves nothing seen. Now is the clock the Inbox reads for them,
// so a test can drive a whole Service (SetClock), and Unpace turns the backoffs off for a replay of the Inbox before
// them.
//
//persona:layer application
package triagepace
