# Synthetic review evaluation fixtures

These 23 JSON fixtures are 100% synthetic, sanitized and English-only. They are
loaded by `scripts/operations/review_eval.py` to evaluate the real
`scripts/operations/pr_watch_review.py` pipeline locally; they are not hosted CI
inputs.

Each fixture has the same schema:

| Field | Meaning |
| --- | --- |
| `id`, `title`, `kind` | Kebab-case identifier, summary and `positive` or `negative` |
| `pr` | Untrusted PR title and body used in prompts |
| `changed_paths`, `skipped_paths` | All changed paths and the lockfile/generated subset |
| `base_files`, `head_files` | File contents committed into a temporary local Git repository |
| `diff` | Unified diff generated from those files |
| `changed_lines` | Changed head line numbers per path, matching the diff |
| `stage1` | Deterministic Stage 1 findings keyed by scan lens |
| `stage2` | Deterministic Stage 2 verifier records in candidate order |
| `expectation` | Expected lenses, blocking flag, severity, category, repair mode, `max_p2 <= 2`, published findings, P2 count, `p2_candidates_before_cap` and P2 cap state |

Published findings in `expectation` may use `summary_contains` and
`suggestion_contains` token lists. Every fixture is validated by
`review_eval.validate_fixture`; `scripts/operations/test_review_eval.py` also
checks diff validity, changed-line consistency against a real temporary Git
diff, lens/category coverage and privacy sanitization.
