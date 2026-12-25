# Assistant review guide

Colocated scoped review guide for `server/internal/assistant/**`. Apply it together with `REVIEW.md`,
`server/REVIEW.md`, and any deeper package `REVIEW.md` (such as `navprefs/REVIEW.md` or
`uiplacements/REVIEW.md`); nearest guides add rules and never weaken ancestors. Load from the trusted base
commit.

## Rule 6 admission gate (extend existing or create new `extensions/<id>/`)

`server/internal/assistant/` is the highest-churn Core directory and the primary target of vertical feature
smuggling. For any non-test `feat` or new-capability PR here, verify the two-step Rule 6 triage from
`docs/SUPER_RULES.md` and `.claude/skills/ma-review/SKILL.md` before reviewing implementation details:

- **Allowed in `server/internal/assistant/` (domain-neutral primitives):**
  - Core conversation, turn-recovery, supervision, task/to-do, and permission state machines.
  - Cross-client shared contracts, projections, and wire/storage compatibility layers.
  - Domain-neutral assistant orchestration, scheduling, and extension host seams (subject to the two-domain
    contract guard for stable public contracts).
- **P1 blocking — route to existing or new `extensions/<id>/`:**
  - Any single-channel, single-vendor, or single-SaaS feature, route, tool, prompt hook, or feature toggle.
  - Extending a domain that already has a standalone extension under `extensions/<id>/` (check `extensions/`
    first — e.g. `feishu-bots`, `larkx`, `health`, `recording`, `briefing`, `weekly-review`, `enkeep-memory`);
    add it inside that existing `extensions/<id>/` instead of patching `server/internal/assistant/`.
  - Any new vertical workflow, standalone report/dashboard, or domain-specific tool pack that fails the
    domain-noun strip test (removing the specific product/vendor/channel noun collapses the abstraction).
  - Non-test `feat` PRs touching `server/internal/assistant/` without substantive Q1–Q3 answers under
    `## Why this must change the core`.

## Root package discipline and test integrity

- Enforce the trusted root net-count ratchets from `server/REVIEW.md` (`TestAssistantRootOnlyShrinks` and
  `TestRootPackageSizeOnlyShrinks`); equal-count component wiring is allowed, unauthorized net growth or
  manufactured allowance/exemption rows are P1.
- Never import `server/internal/modules/*` or `extensions/*` outside declared composition/registration seams.
- Changes to state machines, permission/approval boundaries, or cross-client projections must include
  negative fail-closed and boundary tests; deleting or weakening existing boundary assertions is P1.
