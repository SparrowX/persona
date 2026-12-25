#!/usr/bin/env python3
"""Verify signatures and, on PRs, signed continuity against GitHub's actual base commit."""
import argparse
import os
import pathlib
import re
import subprocess
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog

ROOT = str(catalog.ROOT)
NEW = str(catalog.CATALOG)


def git(*args):
    result = subprocess.run(["git", "-C", ROOT, *args], capture_output=True, timeout=30)
    if result.returncode:
        raise ValueError("cannot read trusted git provenance")
    return result.stdout


# Test-only paths do not change the shipped extension: Python/Go/JS unit tests and test fixtures are
# excluded so a test-only commit cannot trigger an automatic patch release. A directory named `spec` is
# deliberately NOT excluded: production packages live under it (e.g. internal/wa/spec/spec.go); only the
# file suffix patterns below catch *.spec.ts/js/... test modules.
TEST_PATH = re.compile(
    r"(?:^|/)(?:tests?|__tests__)(?:/|$)"
    r"|(?:^|/)test_[^/]+(?:\.py)$"
    r"|(?:^|/)[^/]+_test\.go$"
    r"|(?:^|/)[^/]+\.(?:test|spec)\.(?:ts|js|mjs|cjs)$"
)
# The source manifest is compared structurally (manifest core + tags/icon/replaces), so a version-only
# or metadata edit must not also count as a tree change.
SOURCE_MANIFESTS = ("persona-extension.json", "persona-plugin.json")


def publishable_changed_ids(source_commit, head_sha, only_id=None):
    """Extension ids with non-test shipped files changed between two trusted commits.

    `only_id` restricts the diff to one extension directory (used to replay a deferred extension's
    own baseline window without re-marking extensions that published in between). Returns None when
    git history is unavailable (a shallow clone, missing commit or git failure); callers then degrade
    to manifest comparison instead of failing the publication.
    """
    full_sha(source_commit)
    full_sha(head_sha)
    try:
        result = subprocess.run(
            ["git", "-C", ROOT, "diff", "--name-only", "--no-renames", "-z",
             source_commit, head_sha, "--", "extensions"],
            capture_output=True, timeout=60,
        )
    except OSError:
        return None
    if result.returncode != 0:
        return None
    changed = set()
    for raw in result.stdout.split(b"\0"):
        if not raw:
            continue
        path = raw.decode("utf-8", "replace")
        parts = path.split("/")
        if len(parts) < 3 or parts[0] != "extensions" or parts[2] in SOURCE_MANIFESTS:
            continue
        extension_id = parts[1]
        if only_id is not None and extension_id != only_id:
            continue
        if TEST_PATH.search(path):
            continue
        changed.add(extension_id)
    return changed


def effective_changed_ids(prior_generation, source_commit):
    """Publishable ids changed since the signed predecessor, including each deferred baseline.

    The global predecessor-to-source window misses changes that belonged to an earlier failed run:
    its source_commit has since advanced. Previously deferred extensions therefore diff from their
    own recorded baseline. Returns None when git history is unavailable so callers degrade to
    manifest comparison.
    """
    previous_source = (prior_generation.get("source_commit", "")
                        if isinstance(prior_generation, dict) else "")
    if not isinstance(previous_source, str) or not re.fullmatch(r"[0-9a-f]{40}", previous_source):
        return None
    changed = publishable_changed_ids(previous_source, source_commit)
    if changed is None:
        return None
    for extension_id, baseline in catalog.deferred_extensions(prior_generation).items():
        if baseline == "":
            # Never published: resolution treats a missing prior entry as a first release.
            continue
        if not re.fullmatch(r"[0-9a-f]{40}", baseline):
            continue
        # Scope the baseline window to this id so extensions that already published in between are
        # not re-resolved (which would force another automatic patch).
        extra = publishable_changed_ids(baseline, source_commit, only_id=extension_id)
        if extra is None:
            # The baseline commit is unavailable; conservatively retry the extension.
            changed.add(extension_id)
        else:
            changed.update(extra)
    return changed


def package_descriptors(entry):
    """Immutable archive descriptors across the current release and retained compatibility releases."""
    descriptors = [entry.get("packages", [])]
    descriptors.extend(release.get("packages", []) for release in entry.get("releases", ()))
    return descriptors


def full_sha(value):
    if not isinstance(value, str) or not re.fullmatch(r"[0-9a-f]{40}", value):
        raise ValueError("trusted base must be a full commit SHA")
    return value


def base_payload(data, signature=None):
    body = catalog.loads(data)
    if "payload" in body:
        return catalog.verified_data(data)[0], body["signatures"]
    # Only the initial raw-to-envelope conversion may use a detached signature from the real base tree.
    if signature is None:
        raise ValueError("raw base catalog requires its original detached signature")
    catalog.verify_signature(data, signature)
    catalog.validate_payload(body)
    if body.get("signing_key") != catalog.APPROVED_PUBLIC_KEY:
        raise ValueError("base signing key differs from approved key")
    return data, [signature]


def tree_catalog(ref):
    data = git("show", full_sha(ref) + ":persona-extensions.json")
    signature = None
    if "payload" not in catalog.loads(data):
        signature = catalog.loads(git("show", ref + ":persona-extensions.json.sig"))
    return base_payload(data, signature)


def tree_inventory(ref):
    paths = git("ls-tree", "-r", "--name-only", full_sha(ref), "--", "extensions").decode().splitlines()
    inventory = []
    for path in sorted(paths):
        match = re.fullmatch(r"extensions/([a-z0-9]+(?:-[a-z0-9]+)*)/persona-extension.json", path)
        if not match:
            continue
        m = catalog.loads(git("show", ref + ":" + path))
        if m.get("id") != match[1]:
            raise ValueError("source inventory directory/id mismatch")
        inventory.append(catalog.source_entry(m))
    catalog.validate_entry_identities(inventory)
    return sorted(inventory, key=lambda e: e["manifest"]["id"])


def check_source(generation, base_ref, body, *, base_catalog=None, prior_payload=None):
    full_sha(base_ref)
    source = generation["source_commit"]
    # Commit and repository identity are not taken from a PR/artifact sidecar. The signed source must
    # be in the real base history and carry exactly its current inventory.
    git("merge-base", "--is-ancestor", source, base_ref)
    source_inventory, base_inventory = tree_inventory(source), tree_inventory(base_ref)
    inventory_hash = generation["source_inventory_hash"]
    if catalog.inventory_hash(source_inventory) != inventory_hash or catalog.inventory_hash(base_inventory) != inventory_hash:
        raise ValueError("signed source inventory is stale or does not match trusted PR base")
    if prior_payload is None:
        if base_catalog is not None:
            # In the monorepo the signed index is an untracked download from the distribution repo.
            prior_payload, _ = catalog.verified(base_catalog)
        else:
            # Legacy standalone-repo continuity: persona-extensions.json exists in git history.
            prior_payload, _ = tree_catalog(source)
    if catalog.payload_hash(prior_payload) != generation["base_catalog_hash"]:
        raise ValueError("signed source catalog does not match generation base")
    prior = {entry["manifest"]["id"]: entry for entry in catalog.loads(prior_payload)["extensions"]}
    entries = body["extensions"]
    if generation["mode"] == "bootstrap":
        # Bootstrap is only for the frozen Release migration. Later catalogs
        # must not bypass versions-mode source and compatibility checks.
        frozen = len(prior) == catalog.BOOTSTRAP_ENTRY_COUNT and all(
            "releases" not in entry and all(p["url"].startswith("release:") for p in entry["packages"])
            for entry in prior.values())
        if not frozen or any("releases" in entry for entry in entries):
            raise ValueError("bootstrap requires the frozen Release catalog without releases")
        return
    # Recompute the same deterministic resolution the publisher used: an automatic patch keeps the
    # tracked manifest version, so the catalog inventory is the resolved target, not the raw tree.
    prior_generation = catalog.loads(prior_payload).get("generation") or {}
    previous_source = prior_generation.get("source_commit", "")
    prior_deferred = catalog.deferred_extensions(prior_generation)
    changed_ids = effective_changed_ids(prior_generation, source)
    expected = catalog.expected_catalog_inventory(source_inventory, prior, changed_ids)
    current_by_id = {entry["manifest"]["id"]: entry for entry in entries}
    source_ids = {owned["manifest"]["id"] for owned in source_inventory}
    # Failed extensions keep their prior catalog entry (or stay absent for a first publish). Their
    # deferred map is signed provenance; the healthy inventory below stays strictly resolved.
    expected_by_id = {item["manifest"]["id"]: item for item in expected}
    for extension_id, baseline in catalog.deferred_extensions(generation).items():
        if extension_id not in source_ids:
            raise ValueError(f"{extension_id}: deferred extension is absent from the trusted source inventory")
        previous = prior.get(extension_id)
        current_entry = current_by_id.get(extension_id)
        if previous is None:
            if current_entry is not None:
                raise ValueError(f"{extension_id}: a deferred first release must remain absent from the catalog")
            expected_by_id.pop(extension_id, None)
        else:
            if current_entry is None:
                raise ValueError(f"{extension_id}: deferred extension must retain its signed catalog entry")
            if catalog.canonical_json(catalog.entry_inventory(current_entry)) != \
                    catalog.canonical_json(catalog.entry_inventory(previous)):
                raise ValueError(f"{extension_id}: deferred entry must remain unchanged from the signed catalog")
            if package_descriptors(current_entry) != package_descriptors(previous):
                raise ValueError(f"{extension_id}: deferred extension must keep its published package descriptors")
            expected_by_id[extension_id] = catalog.entry_inventory(previous)
        # Baselines only move backward to the earliest observed failure, never forward to the current tip.
        if extension_id in prior_deferred:
            if baseline != prior_deferred[extension_id]:
                raise ValueError(f"{extension_id}: deferred baseline must preserve its earliest commit")
        else:
            expected_baseline = previous_source if previous is not None else catalog.DEFERRED_INITIAL_BASELINE
            if baseline != expected_baseline:
                raise ValueError(f"{extension_id}: deferred baseline must anchor at the predecessor source commit")
    expected = sorted(expected_by_id.values(), key=lambda item: item["manifest"]["id"])
    current = sorted((catalog.entry_inventory(entry) for entry in entries), key=lambda e: e["manifest"]["id"])
    if catalog.canonical_json(current) != catalog.canonical_json(expected):
        raise ValueError("generated catalog does not match deterministically resolved source inventory")
    for entry in entries:
        extension_id = entry["manifest"]["id"]
        previous = prior.get(extension_id)
        manifest = catalog.current_release(entry)["manifest"]
        expected_fallback = catalog.needs_fallback(manifest, previous)
        if len(entry.get("releases", ())) != int(expected_fallback):
            raise ValueError(f"{extension_id}: expected {'one' if expected_fallback else 'no'} alternate release")
        if expected_fallback:
            # The Hub uses property order to draw configuration forms.
            baseline = catalog.encode(catalog.release_fields(previous))
            if catalog.encode(catalog.release_fields(entry)) != baseline:
                raise ValueError(f"{extension_id}: top-level compatibility release differs from the signed base catalog")
        if "icon" in entry and entry.get("icon_url") != catalog.icon_url(extension_id, entry["icon"], source):
            raise ValueError("generated icon_url differs from the signed source commit")


def check(path=None, *, base_catalog=None, base_signature=None, repository_id=None, base_ref=None):
    try:
        payload, body = catalog.verified(path or NEW)
        if base_catalog is None and base_ref is None:
            return True  # Offline signature check is not a PR continuity verdict.
        if not catalog.known_repository_id(repository_id):
            raise ValueError("PR repository is not an approved source or distribution repository")
        if base_catalog is not None:
            prior, signatures = base_payload(pathlib.Path(base_catalog).read_bytes(), base_signature)
        else:
            prior, signatures = tree_catalog(base_ref)
        wrapper = catalog.loads(pathlib.Path(path or NEW).read_bytes())
        if payload == prior and wrapper["signatures"] == signatures:
            return True  # Unchanged catalog or byte-identical format conversion, never an older payload.
        generation = catalog.validate_generation(body.get("generation"))
        if generation["base_catalog_hash"] != catalog.payload_hash(prior):
            raise ValueError("signed catalog is stale: predecessor differs from actual PR base catalog")
        check_source(generation, base_ref, body, prior_payload=prior)
        return True
    except (ValueError, OSError, TypeError, KeyError, subprocess.SubprocessError) as error:
        print("catalog: " + str(error), file=sys.stderr)
        return False


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["check"])
    parser.add_argument("--catalog", default=NEW)
    parser.add_argument("--base-ref", default=os.environ.get("CATALOG_PR_BASE_SHA") or None)
    parser.add_argument("--repository-id", default=os.environ.get("GITHUB_REPOSITORY_ID"))
    args = parser.parse_args()
    if os.environ.get("GITHUB_EVENT_NAME") == "pull_request" and not args.base_ref:
        parser.error("PR validation requires the GitHub base SHA")
    sys.exit(0 if check(args.catalog, base_ref=args.base_ref, repository_id=args.repository_id) else 1)
