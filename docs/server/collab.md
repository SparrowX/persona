# Multi-agent collaboration (collab)

Audience: maintainers and Agents changing `server/internal/collab` and `server/internal/collabwire`. Nothing here is
an everyday Assistant surface; collaboration groups appear to people only through the Messages tab's `collab` source.

The package implements #18605's two dimensions: virtual collaboration **groups** whose runs are orchestrated by a
run policy, and a formal **organization / OKR graph**. Phase 1 (#19347) shipped groups with the `linear` and
`roundtable` policies, the five-hook `PolicyKernel` and the org / OKR graph. Phase 2 makes `review_panel` real and
freezes the org / OKR graph.

## Phase 2 boundaries

1. **`review_panel` first.** Of the three Phase 1 stubs (`review_panel`, `debate`, `pipeline`), only the review panel
   is built: it is the one with a direct consumer (task review / automatic review needs independent second opinions),
   and it adds no new conversational loop. `debate` and `pipeline` stay stubs.
2. **The org / OKR graph is experimental and frozen.** `OrgNode` (organization, department, direction, team, position),
   `ReportingEdge`, `Objective`, `KeyResult` and `GroupOrgLink` keep their Phase 1 wire shapes and behaviour so stored
   data and tests stay valid, but:
   - no new node kinds, edge kinds, relations or fields (`collabwire`'s `TestOrgGraphKindsFrozen`);
   - run scheduling, review seats and work dispatch never read it: no dispatch file in `collab` and no server package
     outside `collab` / `collabwire` may refer to it (`server/internal/collab/org_freeze_test.go`);
   - the default dispatch route (the assistant's to-dos, leaders and task review) does not import it.

   Why: modelling departments, teams and positions in front of the Agents invites splitting work into many narrow
   roles, each a hop that costs latency and context without improving the result. Persona's dispatch stays "the task
   goes to the Agent that can do it", and the graph remains a record people may keep, not a router. Unfreezing it needs
   its own issue and design.

## Time limits

A run has a wall-clock limit (`max_wall_clock_ms`, five minutes by default) and a member may hold one turn for at most
ten minutes. Both count the Agents' time, not the owner's: while a turn waits for the owner to approve its send, the
run's deadline and the turn's expiry move out by exactly the time the owner takes (`owner_wait.go`). So does the run's
deadline between rounds, while a roundtable waits for the owner to choose what comes next. The approval card
itself expires after fifteen minutes, which stops the run with `timeout_guardrail` so an unanswered card cannot hold a
group. A transport asks through the optional `TurnApprover`; one without it is timed as a whole.

## After a takeover

A takeover, pause or end revokes the turn at once: nothing more is sent, and the next member is not asked. If the
member already had the message, the turn's dispatcher goes on listening for two minutes (`LateReplyWindow`). An answer
in that time, the chair's included, is filed as returned after takeover and never advances the run. The A2A worker may
observe such a task (`GroupTurns.Listening`) but never send for it (`GroupTurns.Live`). Turning collaboration off or
stopping the manager ends the wait. The member's own session is not interrupted.

## Between roundtable rounds

When every speaker of a round has answered, the roundtable waits for the owner (`next_round.go`):

- **Another round** (`POST …/runs/{run}/next-round`, optional `order`) is the owner's decision alone.
- **The chair's suggestion** (`POST …/runs/{run}/advice`) is an approved chair turn whose answer is posted as an
  ordinary message. It decides nothing, and names in it wake nobody. A suggestion that fails leaves the roundtable
  waiting; a restart while it is under way ends the run, as for any other turn.
- **The summary** (`POST …/runs/{run}/summary`) closes the roundtable.

`max_rounds` (3) and `max_no_evidence_rounds` (2) hold for the owner too. A refused round changes nothing, so the summary
stays possible. Evidence is a member's evidence reference or an evidence note on a message of the current round; members'
answers carry no references yet, so in practice the owner's evidence note is what allows a third round. A run that is
out of time or budget offers no round either. The group's detail reports
`next_round` (`available`, and the `limit` in the way), and clients only show it.

On the Web, Another round and the chair's suggestion are Interface layout entries
(`core/messages.collaboration-next-round`, `core/messages.collaboration-chair-advice`) that start hidden; the owner turns
them on. The summary is always there.

## What a result links to

A roundtable's resolution may link to todos and to one decision card (`links.go`). Only the owner links
(`PUT …/runs/{run}/links`, which replaces the links). The chair may propose: lines `Link todo: <id>` or `Link card: <id>`
at the end of its summary become `proposed_todo_ids` and `proposed_card_ref`, and are taken off the text. A proposal
links nothing.

Before saving, the manager checks each new target: a todo through the assistant, a decision card in its own interaction
records, where only a question that is not private, and is answered or still open and in time, counts. A target that cannot be
looked up is not linked. The records are that manager's own: with several managers on a hub, the Web offers only the
to-dos and cards of the manager the group's requests go to (the hub's default), whichever assistant is picked. Links are
references: they change neither the run nor the todo or card, and nobody is told.

On the Web this is the Interface layout entry `core/messages.collaboration-result-links`, which also starts hidden.

## The review panel

`Engine.RunReviewPanel(ctx, collabwire.ReviewPanelRequest)` asks two or three heterogeneous reviewers to judge the
same artifact in parallel and reduces their independent opinions into a `collabwire.ReviewPanelResult`.

### Runner

Reviewers run through a `collab.ReviewRunner` set with `collab.WithReviewRunner`:

```go
type ReviewRunner interface {
	Review(ctx context.Context, assignment collabwire.ReviewAssignment) (collabwire.ReviewOpinion, error)
}
```

A real runtime implements it by sending the assignment to the reviewer's Agent session or model and parsing a
structured reply; tests inject a scripted runner (`review_panel_test.go`). The Engine calls the runner once per seat
and attempt, concurrently, outside its lock. Each `ReviewAssignment` carries the reviewer seat (participant and model),
the subject, artifact, criteria, dimensions, evidence references, the scoped room context with the seat's own
`TurnPermit`, the attempt number, the tokens left in the panel budget and the attempt deadline. Reviewers answer only
through the runner: their permit is never the run's active turn, so `SubmitTurn` rejects it.

### Seats

- 2 to 3 seats (`ReviewPanelMinReviewers`, `ReviewPanelMaxReviewers`). Requested seats must be group members that can
  act autonomously (not human, not observer, not a draft-relay personal agent); each may name a model.
- **Heterogeneous:** non-empty models on one panel must differ (case-insensitive); an empty model means the runtime's
  default.
- Without requested seats the `review_panel` kernel picks them: members with the `reviewer` role first, then other
  autonomous agents, capped at three.
- The actor must be a member and not an observer; a group with a running or queued run is refused.

### Guardrails

`ReviewPanelLimits` (zero values take defaults, `NormalizedReviewPanelLimits`):

| Limit | Default | Effect |
| --- | --- | --- |
| `reviewer_timeout_ms` | 120 s | one attempt; the Engine stops waiting even when a runner ignores its context |
| `panel_timeout_ms` | max(180 s, attempt timeout × attempts) | the whole panel; unfinished seats are `timed_out`, stop reason `timeout_guardrail` |
| `max_attempts` | 1, at most 3 | a seat that errors, times out or returns no valid verdict is retried up to this many attempts |
| `max_total_tokens` | none | once the reviewers' reported tokens exceed it, the other seats are cancelled, stop reason `causal_budget_exhausted`, and the verdict is never `accept` |
| `min_quorum` | majority of seats (1 of 2, 2 of 3) | fewer valid opinions make the verdict `inconclusive` |
| `divergence_spread` | 30 | a dimension whose max − min reaches it is a disagreement |

There is exactly one round: the panel never loops or hands off, so it cannot ping-pong. A failed, timed-out, invalid
or cancelled seat only marks the result `degraded`; the others still count. The caller's context ending stops the run
with `timeout_guardrail` and returns the caller's error. An owner `Takeover` during the panel quarantines it: nothing is
appended, the verdict is `inconclusive` and the stop reason is the run's (`owner_takeover`).

### Result

- `checks`: one `ReviewPanelCheck` (`criterion`, `met`, `evidence`, the assistant's `ReviewCheck` shape) per criterion,
  requested criteria first and then any a reviewer added. A criterion is met only on a strict majority of the opinions
  that judged it; a tie, or no vote, is not met. The evidence names the reviewers and models on the winning side.
- `criteria`: the vote tallies behind each check, with every reviewer's evidence.
- `dimensions`: votes, rounded mean, min, max and spread per dimension; scores are clamped to 0–100.
- `disagreements`: the verdict (when reviewers' verdicts differ), each split criterion and each divergent dimension,
  with every reviewer's position and model.
- `verdict`: `inconclusive` without quorum; else `rework` when any criterion is not met; else `rework` when rework votes
  are at least the accept votes; else `accept` when anyone accepted; else `inconclusive`.
- `reviewers`: each seat's status (`completed`, `failed`, `timed_out`, `invalid`, `cancelled`), attempts and opinion;
  a seat that did not complete carries a typed `failure`: a closed `code` (`budget_exhausted`, `timeout`,
  `invalid_opinion`, `failed`) and a `message` for people.

The group records each completed opinion as the reviewer's `statement` and the summary as a `chair_summary` from the
Review Panel; the run converges (or stops at its guardrail) with a `recommendation` resolution whose minority
objections list the disagreements. A panel result is a recommendation, never an approval: accepting a task stays with
task review.

### Next

Hooking the panel into task review (a `ReviewRunner` over the node's Agent runtimes, mapping `checks` to
`ReviewCheck`) is the next step; it needs no change to the panel contract.
