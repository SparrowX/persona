// Where "Rewind to here" sits on a message Persona drew without a menu. A chunk of its own.
import type { UserMessage } from "../../lib/turns";
import { useChatContext } from "./chat-context";
import { RewindHere } from "./RewindHere";

/** Comes right after the message. A message drawn in full has it over its lower right corner, taking no room; one drawn as a row (a
 *  supervision card, a promoted relay), whose own controls are there, and one in a trace have it on a line below. */
export function RewindSlot({ msg, trace }: { msg: UserMessage; trace?: boolean }) {
  const { collaborationRoles } = useChatContext();
  const row = trace || msg.promotedRelay || (collaborationRoles && msg.source?.kind === "supervision" && !msg.compactAutomated);
  return (
    <div className={row ? "-ml-2 self-start empty:hidden" : "relative -mt-3.5 h-0 empty:hidden"}>
      <RewindHere itemId={msg.id} over={!row} />
    </div>
  );
}
