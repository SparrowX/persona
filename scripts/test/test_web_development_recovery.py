"""Malformed recovery manifests and archive extraction stay fail-closed."""
import copy
import gzip
import io
import json
import os
import stat
import subprocess
import sys
from pathlib import Path
import tarfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))  # the suites run from scripts/test, where `scripts` is no package
import test_web_development_update as fixtures  # noqa: E402

webdev = fixtures.webdev


class RecoveryValidation(unittest.TestCase):
    def setUp(self):
        self.fixture = fixtures.DevelopmentFixtures()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.root = self.fixture.root
        self.request = self.fixture.history_fixture()
        self.request.update(from_version="web-dev-saved", from_commit="b" * 40,
                            from_build=202611120001, from_updated_at="2026-11-12T10:00:00Z",
                            platform="linux-amd64")
        nodes = self.root / "nodes"
        nodes.mkdir()
        (nodes / "personad-linux-arm64").write_bytes(b"different native Node")
        self.request["node_directory"] = str(nodes)
        with fixtures.contextlib.redirect_stdout(io.StringIO()):
            receipt = webdev.snapshot(self.request)
        self.path = Path(self.request["runtime"]) / "update/development-backups" / receipt["id"]
        self.manifest = json.loads((self.path / "manifest.json").read_text())

    def save_manifest(self, value):
        (self.path / "manifest.json").write_text(json.dumps(value))

    def test_malformed_schema_is_value_error_in_verify_list_and_prepare(self):
        changes = [
            ("programs", []), ("nodes", []), ("files", []), ("roots", "root"),
            ("databases", True), ("from_build", True), ("created_at", []),
            ("from_version", ["wrong type"]), ("from_commit", "invalid"),
            ("programs.personad", []), ("programs.personad.sha256", []),
            ("programs.personad.file", []), ("programs.personad.file", "../outside.gz"),
            ("programs.personad.file", "/outside.gz"),
            ("programs.personad.file", "C:\\outside.gz"),
            ("programs.personad.target", {"not": "a path"}),
            ("nodes.linux-arm64.sha256", 123), ("files.files.tar.gz", None),
            ("backup_policy_version", True), ("backup_policy_version", 0),
            ("backup_scope", []), ("backup_scope.runtime_paths", ["../outside"]),
            ("backup_scope.runtime_exclusions", ["cache/", "cache/"]),
            ("backup_scope.knowledge_exclusions", [None]),
        ]
        values = [None, [], 42]
        for field, value in changes:
            modified = copy.deepcopy(self.manifest)
            # Dotted artifact names are keys, not traversal components.
            keys = ["files", "files.tar.gz"] if field == "files.files.tar.gz" else field.split(".")
            parent = modified
            for key in keys[:-1]:
                parent = parent[key]
            parent[keys[-1]] = value
            values.append(modified)
        wrong = copy.deepcopy(self.manifest)
        wrong["programs"]["personad"].update(file="node-linux-arm64.gz", sha256=wrong["nodes"]["linux-arm64"]["sha256"])
        values.append(wrong)
        for field in ("backup_policy_version", "backup_scope"):
            missing = copy.deepcopy(self.manifest)
            del missing[field]
            values.append(missing)
        for i, value in enumerate(values):
            with self.subTest(case=i):
                self.save_manifest(value)
                with self.assertRaises(ValueError):
                    webdev.verify(self.path)
                with self.assertRaises(ValueError):
                    webdev.backup_version(self.path)
                self.assertEqual(webdev.backups(self.request), {"backups": []})
                work = self.root / f"prepare-{i}"
                work.mkdir()
                with self.assertRaises(ValueError):
                    webdev.prepare_backup(dict(self.request, backup_id=self.path.name, work=str(work), candidate=None))
                self.assertFalse((work / "artifacts").exists())

    def test_legacy_snapshot_without_policy_metadata_remains_recoverable(self):
        # The old collector saved the whole runtime. Verify the stored archive
        # using its own inventory, even when it includes paths now out of scope.
        self.archive([("root-0", "directory", ""), ("root-0/hub.json", "file", "{}"),
                      ("root-0/task-workspaces", "directory", ""),
                      ("root-0/task-workspaces/old", "file", "legacy data")])
        legacy = json.loads((self.path / "manifest.json").read_text())
        del legacy["backup_policy_version"]
        del legacy["backup_scope"]
        self.save_manifest(legacy)
        self.assertEqual(webdev.read_manifest(self.path), legacy)
        self.assertEqual(webdev.verify(self.path), legacy)
        self.assertEqual([v["id"] for v in webdev.backups(self.request)["backups"]], [self.path.name])

        work = self.root / "prepare-legacy"
        work.mkdir()
        staged = webdev.prepare_backup(dict(self.request, backup_id=self.path.name, work=str(work), candidate=None))
        self.assertEqual(staged["backup_policy_version"], 0)
        artifacts = Path(staged["artifacts"])
        self.assertEqual(sorted(p.name for p in artifacts.iterdir()), ["personad-linux-amd64.gz", "personad-linux-arm64.gz"])
        self.assertEqual(gzip.decompress((artifacts / "personad-linux-amd64.gz").read_bytes()), b"fixture installed program")
        destination = self.root / "legacy-history"
        webdev.extract_history(self.path, destination)
        self.assertEqual((destination / "root-0/task-workspaces/old").read_text(), "legacy data")

        root = webdev.backup_entries(dict(self.request, backup_id=self.path.name))
        self.assertNotIn("policy_version", root["backup"])
        workspace = next(e for e in root["entries"] if e["name"] == "task-workspaces")
        self.assertTrue(workspace["included"])
        self.assertEqual(workspace["purpose_key"], "task_workspaces")
        tree = webdev.backup_entries(dict(self.request, backup_id=self.path.name, path=workspace["path"]))
        self.assertEqual([e["name"] for e in tree["entries"]], ["old"])
        self.assertNotIn("legacy data", json.dumps(tree))

    def test_backup_entries_reads_saved_headers_and_reports_artifact_sizes(self):
        request = dict(self.request, backup_id=self.path.name)
        with patch.object(tarfile.TarFile, "extractfile", side_effect=AssertionError("inspection read an archived file")), \
                patch.object(webdev, "digest", side_effect=AssertionError("inspection rehashed a payload")):
            root = webdev.backup_entries(request)
            data = webdev.backup_entries(dict(request, path="data"))
        self.assertEqual(root["backup"], {
            "id": self.path.name, "version": self.manifest["from_version"], "commit": self.manifest["from_commit"],
            "build": self.manifest["from_build"], "created_at": self.manifest["created_at"],
            "updated_at": self.manifest["from_updated_at"], "policy_version": webdev.BACKUP_POLICY_VERSION,
        })
        entries = {e["name"]: e for e in root["entries"]}
        for name in ("program-personad.gz", "node-linux-arm64.gz"):
            self.assertEqual(entries[name]["kind"], "program")
            self.assertEqual(entries[name]["size"], (self.path / name).stat().st_size)
        self.assertEqual(entries["Hub database"]["size"], (self.path / "database-0.dump").stat().st_size)
        self.assertEqual((entries["data"]["file_count"], entries["data"]["size"]), (1, len("synthetic history")))
        self.assertEqual(entries["secret.key"]["purpose_key"], "hub_secret_key")
        self.assertEqual(data["entries"][0]["purpose_key"], "knowledge_base")
        self.assertEqual(data["parent"], "")
        self.assertEqual(data["breadcrumbs"], [{"name": "data", "path": "data"}])
        self.assertEqual([e["name"] for e in data["entries"]], ["history.txt"])
        for secret in ("effective-databases.json", "fixture-key", "synthetic history",
                       self.request["hub_database"], str(self.path.parent), str(self.root)):
            self.assertNotIn(secret, json.dumps((root, data)))

    def test_backup_entries_maps_manifest_roots_without_exposing_locations(self):
        external = self.root / "private-source-location"
        self.manifest["roots"].insert(0, str(external))
        self.archive([("root-0", "directory", ""), ("root-0/file", "file", "saved extra"),
                      ("root-1", "directory", ""), ("root-1/hub.json", "file", "{}"),
                      ("root-1/data", "directory", ""), ("root-1/data/note", "file", "saved note")])
        for runtime in (self.request["runtime"], str(self.root / "relocated-runtime")):
            with self.subTest(runtime=runtime):
                config = {"backup": {"directory": str(self.path.parent)}}
                request = dict(self.request, runtime=runtime, backup_id=self.path.name, config=config)
                tree = webdev.backup_entries(request)
                self.assertNotIn(external.name, json.dumps(tree))
                extra = next(e for e in tree["entries"] if e["purpose_key"] == "saved_extra_root")
                self.assertEqual(extra["file_count"], 1)
                self.assertEqual([e["name"] for e in webdev.backup_entries(dict(request, path=extra["path"]))["entries"]], ["file"])
                self.assertEqual([e["name"] for e in webdev.backup_entries(dict(request, path="data"))["entries"]], ["note"])

    def test_backup_entries_rejects_unsafe_bookmarks_and_linked_snapshot_files(self):
        request = dict(self.request, backup_id=self.path.name)
        for path in ("/data", "../data", "data/../web", "data//history.txt", "data/.", "data/",
                     "data\\history.txt", "data/\x00", "hub.json"):
            with self.subTest(path=path), self.assertRaises(ValueError):
                webdev.backup_entries(dict(request, path=path))
        for ident in ("", "../" + self.path.name, self.path.name + "/manifest.json", "not-a-snapshot"):
            with self.subTest(id=ident), self.assertRaises(ValueError):
                webdev.backup_entries(dict(request, backup_id=ident))
        for name in ("manifest.json", "files.tar.gz", "database-0.dump"):
            with self.subTest(name=name):
                file = self.path / name
                outside = self.root / name
                file.rename(outside)
                file.symlink_to(outside)
                try:
                    with self.assertRaises(ValueError):
                        webdev.backup_entries(request)
                finally:
                    file.unlink()
                    outside.rename(file)
        link = self.path.with_name("snapshot-20261112000000000000-" + "c" * 12)
        link.symlink_to(self.path)
        with self.assertRaises(ValueError):
            webdev.backup_entries(dict(request, backup_id=link.name))

    def test_staged_native_hash_is_checked_after_compressed_checksum(self):
        work = self.root / "prepare"
        work.mkdir()
        original = webdev.digest
        def change_after_hash(path, on_read=None):
            result = original(path, on_read)
            if path.parent.name == "artifacts":
                path.write_bytes(gzip.compress(b"changed after compressed checksum"))
            return result
        with patch.object(webdev, "digest", change_after_hash), self.assertRaisesRegex(ValueError, "native|program checksum"):
            webdev.prepare_backup(dict(self.request, backup_id=self.path.name, work=str(work), candidate=None))

    def test_manifest_timestamps_keep_utc_and_offsets_but_require_a_timezone(self):
        for field in ("created_at", "from_updated_at"):
            for value in ("2026-11-12T10:00:00Z", "2026-11-12T10:00:00.123456Z", "2026-11-12T18:00:00+08:00"):
                with self.subTest(field=field, value=value):
                    modified = copy.deepcopy(self.manifest)
                    modified[field] = value
                    self.save_manifest(modified)
                    self.assertEqual(webdev.verify(self.path)[field], value)
            for value in ("2026-11-12T10:00:00", "2026-11-12T10:00:00ZZ", "invalid"):
                with self.subTest(field=field, value=value):
                    modified = copy.deepcopy(self.manifest)
                    modified[field] = value
                    self.save_manifest(modified)
                    with self.assertRaisesRegex(ValueError, "timestamp"):
                        webdev.verify(self.path)

    def archive(self, members, metadata=None):
        archive = self.path / "files.tar.gz"
        with tarfile.open(archive, "w:gz") as output:
            for name, kind, content in members:
                entry = tarfile.TarInfo(name)
                for key, value in (metadata or {}).get(name, {}).items():
                    setattr(entry, key, value)
                if kind == "file":
                    data = content.encode(); entry.size = len(data)
                    output.addfile(entry, io.BytesIO(data))
                else:
                    entry.type = {"directory": tarfile.DIRTYPE, "symlink": tarfile.SYMTYPE,
                                  "hardlink": tarfile.LNKTYPE, "fifo": tarfile.FIFOTYPE,
                                  "character": tarfile.CHRTYPE, "block": tarfile.BLKTYPE}[kind]
                    if kind in ("symlink", "hardlink"): entry.linkname = content
                    output.addfile(entry)
        manifest = copy.deepcopy(self.manifest)
        manifest["files"]["files.tar.gz"] = webdev.digest(archive)
        self.save_manifest(manifest)

    def test_unsafe_archive_members_and_links_are_rejected_before_extracting(self):
        normal = [("root-0", "directory", ""), ("root-0/data", "directory", ""), ("root-0/data/history.txt", "file", "saved history")]
        attacks = [[(name, "file", "outside")] for name in ["/escape", "root-0/../../escape", "root-0\\..\\escape", "C:/escape", "//host/share/escape", "root-0/C:escape", "root-0/data/./history.txt"]]
        attacks += [[("root-0/link", "symlink", target)] for target in
                    ("/outside", "C:outside", "..\\outside", "../../outside", "missing", "../root-0/data/history.txt")]
        attacks += [[("root-0/link", "symlink", "data"), ("root-0/link/escape", "file", "unexpected")],
                    [("root-0/data/history.txt", "file", "duplicate")],
                    [("root-0/a", "symlink", "b"), ("root-0/b", "symlink", "a")]]
        attacks += [[("root-0/special", kind, "")] for kind in ("fifo", "character", "block")]
        for i, attack in enumerate(attacks):
            with self.subTest(case=i):
                self.archive(normal + attack)
                with self.assertRaises(ValueError): webdev.verify(self.path)
                with self.assertRaises(ValueError):
                    webdev.backup_entries(dict(self.request, backup_id=self.path.name))
                destination = self.root / f"recover-{i}"
                with self.assertRaises(ValueError): webdev.extract_history(self.path, destination)
                self.assertFalse(destination.exists())
        self.assertFalse((self.root / "escape").exists())

    def test_legal_history_and_relative_link_restore_into_empty_directory(self):
        # Member order cannot make a validated link or child become a write path.
        self.archive([("root-0/latest", "symlink", "data"),
                      ("root-0/data/latest", "symlink", "history.txt"),
                      ("root-0/data/history.txt", "file", "saved history"),
                      ("root-0/data", "directory", ""), ("root-0", "directory", "")])
        destination = self.root / "recovered"
        webdev.extract_history(self.path, destination)
        link = destination / "root-0/data/latest"
        self.assertTrue(link.is_symlink())
        self.assertEqual(link.read_text(), "saved history")
        self.assertTrue(link.resolve().is_relative_to(destination.resolve()))  # macOS temp dirs sit behind /var -> /private/var
        self.assertTrue((destination / "root-0/latest").is_symlink())
        self.assertEqual((destination / "root-0/latest/history.txt").read_text(), "saved history")
        self.assertEqual((Path(self.request["runtime"]) / "data/history.txt").read_text(), "synthetic history")
        with self.assertRaises(ValueError): webdev.extract_history(self.path, destination)
        cli_destination = self.root / "cli-recovered"
        result = subprocess.run([sys.executable, str(fixtures.ROOT / "server/internal/update/webdev.py"),
                                 "extract-history", str(self.path), str(cli_destination)], capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0)
        self.assertEqual((cli_destination / "root-0/data/latest").read_text(), "saved history")

    def test_extraction_preserves_data_and_safe_modes_without_archive_ownership(self):
        stamp = 1600000000
        self.archive([("root-0", "directory", ""), ("root-0/data", "directory", ""),
                      ("root-0/data/history.txt", "file", "saved history"),
                      ("root-0/run", "file", "saved executable")], metadata={
            "root-0": {"mode": 0o2777, "mtime": stamp},
            "root-0/data": {"mode": 0, "mtime": stamp},
            "root-0/data/history.txt": {"mode": 0o6677, "uid": 12345, "gid": 12345,
                                       "uname": "archive-owner", "gname": "archive-group", "mtime": stamp},
            "root-0/run": {"mode": 0o7777, "mtime": stamp},
        })
        destination = self.root / "recovered"
        webdev.extract_history(self.path, destination)
        for name in ("", "root-0", "root-0/data"):
            self.assertEqual(stat.S_IMODE((destination / name).stat().st_mode), 0o700)
        for name, content, mode in (("data/history.txt", "saved history", 0o644),
                                    ("run", "saved executable", 0o755)):
            file = destination / "root-0" / name
            self.assertEqual(file.read_text(), content)
            self.assertEqual(stat.S_IMODE(file.stat().st_mode), mode)
            self.assertEqual(file.stat().st_uid, os.getuid())
            self.assertEqual(file.stat().st_gid, destination.stat().st_gid)
            self.assertEqual(file.stat().st_mtime, stamp)
        self.assertEqual((destination / "root-0/data").stat().st_mtime, stamp)

    def test_extraction_refuses_linked_destination_without_touching_target(self):
        target = self.root / "empty-target"
        target.mkdir()
        destination = self.root / "linked-destination"
        destination.symlink_to(target, target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "empty directory"):
            webdev.extract_history(self.path, destination)
        self.assertEqual(list(target.iterdir()), [])
        self.assertTrue(destination.is_symlink())

    def test_snapshot_round_trips_managed_hard_link_and_absolute_skill_link(self):
        runtime = Path(self.request["runtime"]).resolve()
        skills = runtime / "skills"
        skill = skills / "example"
        skill.mkdir(parents=True)
        marker = runtime / "assistant/.agents/skills/persona-views/.persona-managed"
        marker.parent.mkdir(parents=True)
        marker.write_text("managed")
        owner = runtime / "assistant/.agents/skills/.persona-views-managed"
        os.link(marker, owner)
        link = runtime / "assistant/.claude/skills/example"
        link.parent.mkdir(parents=True)
        link.symlink_to(skill)
        (runtime / "assistant/skill-directory").symlink_to(skills)
        (runtime / "assistant/example").symlink_to(runtime / "assistant/skill-directory/example")

        with fixtures.contextlib.redirect_stdout(io.StringIO()):
            receipt = webdev.snapshot(self.request)
        snapshot = self.path.parent / receipt["id"]
        webdev.verify(snapshot)
        with tarfile.open(snapshot / "files.tar.gz") as archive:
            hard = archive.getmember("root-0/assistant/.agents/skills/persona-views/.persona-managed")
            self.assertTrue(hard.islnk())
            self.assertEqual(hard.linkname, "root-0/assistant/.agents/skills/.persona-views-managed")
            soft = archive.getmember("root-0/assistant/.claude/skills/example")
            self.assertTrue(soft.issym())
            self.assertEqual(soft.linkname, "../../../skills/example")
        destination = self.root / "recovered"
        webdev.extract_history(snapshot, destination)
        restored = destination / "root-0"

        def recovered(path):
            return restored / path.relative_to(runtime)

        self.assertTrue(os.path.samefile(recovered(owner), recovered(marker)))
        self.assertEqual(recovered(marker).read_text(), "managed")
        self.assertEqual(os.readlink(recovered(link)), "../../../skills/example")
        self.assertEqual(recovered(link).resolve(), recovered(skill).resolve())
        self.assertEqual(os.readlink(restored / "assistant/example"), "../skills/example")

    def test_forward_hard_link_across_two_inventoried_roots(self):
        self.manifest["roots"].append(str(self.root / "extra"))
        self.archive([("root-0", "directory", ""), ("root-1", "directory", ""),
                      ("root-0/soft", "symlink", "alias"), ("root-0/alias", "hardlink", "root-1/file"),
                      ("root-1/file", "file", "contents")])
        destination = self.root / "recovered"
        webdev.extract_history(self.path, destination)
        self.assertTrue(os.path.samefile(destination / "root-1/file", destination / "root-0/alias"))
        self.assertEqual((destination / "root-0/soft").read_text(), "contents")

    def test_invalid_hard_links_identify_member_before_extraction(self):
        members = [("root-0", "directory", ""), ("root-0/file", "file", "contents"),
                   ("root-0/soft", "symlink", "file"), ("root-0/hard", "hardlink", "root-0/file")]
        for target in ("/outside", "../outside", "root-0/../root-0/file", "root-1/file", "root-0/missing",
                       "root-0", "root-0/soft", "root-0/hard", "root-0/invalid"):
            with self.subTest(target=target):
                self.archive(members + [("root-0/invalid", "hardlink", target)])
                destination = self.root / "recovered"
                with self.assertRaisesRegex(ValueError, "root-0/invalid"):
                    webdev.verify(self.path)
                with self.assertRaisesRegex(ValueError, "root-0/invalid"):
                    webdev.extract_history(self.path, destination)
                self.assertFalse(destination.exists())

    def test_snapshot_rejects_symlinks_outside_collected_tree_with_member_name(self):
        runtime = Path(self.request["runtime"]).resolve()
        other = self.root / "other"
        other.mkdir()
        (other / "file").touch()
        excluded = runtime / "cache"
        excluded.mkdir(exist_ok=True)
        (excluded / "file").touch()
        link = runtime / "data/link"
        progress = webdev.Progress("backing_up")
        progress.step("archive_files")
        for target in (other / "file", "../../other/file", runtime, excluded / "file",
                       str(runtime) + "/data/../data/history.txt", runtime / "missing"):
            with self.subTest(target=target):
                link.symlink_to(target)
                with self.assertRaisesRegex(ValueError, "root-0/data/link"):
                    webdev.archive_history(webdev.HistoryScope((runtime, other), runtime), set(),
                                          self.root / "archive.tar.gz", progress)
                link.unlink()


if __name__ == "__main__":
    unittest.main()
