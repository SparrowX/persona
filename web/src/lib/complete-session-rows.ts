// The store marks session objects it received as complete detail/full rows (exact lookup, full `session` event).
// Bounded summary rows, legacy list rows and list/delta upserts omit the task arrays and are not marked, even when a
// merge keeps older task arrays on the resulting object. Background badges use this to tell "the running list is
// current and lacks this task" from "the list row does not carry the arrays".
import type { Session } from "./types";

const completeRows = new WeakSet<Session>();

/** Records a row known to carry the complete session projection. */
export function markCompleteSessionRow(row: Session): void {
  completeRows.add(row);
}

/** Whether this exact object was received as a complete row. Merge copies start unmarked and are re-marked by the
 *  store when a complete row updates them. */
export function isCompleteSessionRow(row: Session | undefined): boolean {
  return Boolean(row && completeRows.has(row));
}
