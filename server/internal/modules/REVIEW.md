# Internal modules review guide

Colocated scoped review guide for `server/internal/modules/**`. Apply it together with `REVIEW.md`,
`server/REVIEW.md`, and `server/internal/modules/AGENTS.md`; nearest guides add rules and never weaken
ancestors. Load from the trusted base commit.

## Rule 6 admission gate (no new vertical modules; extend or create `extensions/<id>/`)

`server/internal/modules/` holds only existing permanent built-in modules (such as `task-workspace`) and
shrinking legacy `internal_temp` implementations awaiting migration. It is **not** a landing zone for new
vertical features:

- **P1 blocking — route to existing or new `extensions/<id>/`:**
  - Adding any new vertical module package under `server/internal/modules/` or growing the `internal_temp`
    inventory.
  - Adding new vertical features, channels, vendor integrations, or user-facing options to a legacy
    `internal_temp` module instead of iterating its matching `extensions/<id>/` (check `extensions/` first) or
    creating a new standalone `extensions/<id>/`.
  - Smuggling unrelated vertical capabilities into a permanent built-in module to bypass `extensions/<id>/`
    admission.
- **Allowed in `server/internal/modules/`:**
  - Bug fixes, compatibility/migration work, and retirement cleanups on existing `internal_temp` modules as
    they migrate to `extensions/<id>/`.
  - Scoped improvements to declared permanent built-ins that strictly stay inside their existing domain and
    preserve `modapi` isolation.

## Module isolation invariants

- Modules reach Core only through `modapi` and declared contract packages; Core must never reference a module
  (`schema/module-classification.txt`, `scripts/test/test_core_references_no_module.py`).
- Preserve runtime switches, `persona_core_only` builds, single-writer dataset ownership, and clean
  disable/re-enable behavior (withdrawing routes, tools, and jobs without data loss or duplication).
