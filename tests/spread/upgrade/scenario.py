"""Exercise the shipped upgrade CLI, active selection, data, fencing, and recovery."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import time
import zipfile

from harness import Daemon


def publish_revision(daemon, variant):
    archive = daemon.root / "revision.zip"
    script = Path(__file__).parents[1].joinpath("lib/dispatch").read_bytes()
    # Every hook on the new revision proves both new package and retained mutable data.
    script = (b'#!/usr/bin/python3\nfrom pathlib import Path\nimport subprocess\n'
              b'assert Path("revision").read_text() == "v2"\n'
              b'assert Path("state.db").read_text() == "persisted"\n'
              b'assert not Path("old-only").exists()\n'
              b'assert subprocess.check_output(["config-get", "extra"], text=True).strip() == "new-default"\n'
              + script)
    with zipfile.ZipFile(archive, "w") as charm:
        charm.writestr("metadata.yaml", "name: " + ("renamed-test" if variant == "renamed" else "spread-test") + "\n")
        charm.writestr("config.yaml", "options:\n  status:\n    type: string\n    default: world\n"
                       "  extra:\n    type: string\n    default: new-default\n")
        charm.writestr("revision", "v2")
        names = ["dispatch"] if variant not in ("standalone", "missing") else [
            "hooks/" + name for name in ("upgrade-charm", "config-changed", "update-status",
                                        "leader-elected", "stop", "remove")
            if variant != "missing" or name != "upgrade-charm"]
        for name in names:
            info = zipfile.ZipInfo(name)
            info.external_attr = 0o100755 << 16
            charm.writestr(info, script)
    checksum = hashlib.sha256(archive.read_bytes()).hexdigest()
    archive.rename(daemon.root / "source" / checksum)
    (daemon.root / "source" / (checksum + ".manifest")).write_text("name: spread-test\n")
    return checksum


def finished(daemon, change, status="Done"):
    daemon.wait(lambda: any(c["id"] == change and c["status"] == status for c in daemon.changes()),
                "upgrade change " + status, timeout=2)


def installation(daemon):
    return next(task for task in daemon.checkpoint()["tasks"].values()
                if task["kind"] == "run-hook" and task["data"]["hook-name"] == "install")


def lifecycle(daemon):
    return daemon.checkpoint()["data"]["charm-lifecycle-" + installation(daemon)["id"]]


def rejected(daemon, command, *args):
    count = len(daemon.changes())
    result = subprocess.run([daemon.binary, command, daemon.checksum, *args],
        env={**os.environ, "CHARMD": str(daemon.root)}, capture_output=True, text=True, timeout=2)
    assert result.returncode != 0, result
    assert "outstanding upgrade" in result.stderr, result.stderr
    assert len(daemon.changes()) == count


def assert_fenced(daemon, change, target):
    before, count = daemon.history(), len(daemon.changes())
    assert daemon.upgrade_charm(target) == change
    rejected(daemon, "stop")
    rejected(daemon, "install")
    rejected(daemon, "upgrade", "f" * 64)
    daemon.config("buffered")
    daemon.advance(7200)
    deadline = time.monotonic() + 0.1
    while time.monotonic() < deadline:
        assert daemon.history() == before, daemon.history()
        assert len(daemon.changes()) == count, daemon.changes()
        time.sleep(0.01)


def recover_checkpoint(daemon, change, variant):
    daemon.stop()
    saved = daemon.checkpoint()
    ids = saved["changes"][change]["task-ids"]
    config = variant.startswith("config-")
    task = saved["tasks"][ids[5 if config else 3]]
    task["status"] = 3  # Doing, before task-runner completion.
    task.pop("ready-time", None)
    step = variant.removeprefix("config-")
    task["data"]["hook-state"]["step"] = {"queued": "queued", "executed": "done", "committed": "committed"}[step]
    if step == "queued":
        task["data"]["hook-state"]["invocation"] = {}
    if not config:
        for task_id in ids[4:]:
            downstream = saved["tasks"][task_id]
            downstream["status"] = 2  # Do.
            downstream.pop("ready-time", None)
            if downstream["kind"] == "run-hook":
                downstream["data"]["hook-state"] = {"step": "queued"}
    saved["changes"][change].pop("ready-time", None)
    daemon.write("state.json", json.dumps(saved))
    before = len([row for row in daemon.history() if row[:2] == ["begin", "upgrade-charm"]])
    daemon.start()
    finished(daemon, change)
    after = len([row for row in daemon.history() if row[:2] == ["begin", "upgrade-charm"]])
    assert after == before + (1 if step == "queued" else 0), daemon.history()


def run(variant):
    daemon = Daemon(leader=variant != "leadership", dispatch=variant != "standalone",
                    update_status_interval="1m", controlled_clock=True, revision="v1")
    with daemon:
        daemon.install()
        daemon.settled(2 if variant == "leadership" else 3)
        original = daemon.root / "charms" / daemon.checksum
        (original / "state.db").write_text("persisted")
        target = publish_revision(daemon, variant)
        blocked = variant in ("dispatch", "leadership", "canceled", "interrupted", "config-interrupted")
        hook = "config-changed" if variant == "config-interrupted" else "upgrade-charm"
        if blocked:
            (daemon.root / ("block-" + hook)).touch()
        elif variant in ("failure", "config-failure"):
            (daemon.root / ("fail-" + ("config-changed" if variant == "config-failure" else "upgrade-charm"))).touch()
        start = len(daemon.history())
        change = daemon.upgrade_charm(target)
        assert daemon.upgrade_charm(target) == change
        if blocked:
            daemon.wait(lambda: (daemon.root / "waiting").exists(), "active upgrade hook", timeout=2)
            rejected(daemon, "stop")
            rejected(daemon, "install")
            rejected(daemon, "upgrade", "f" * 64)
            daemon.advance(120)
            assert not any(c["kind"] == "update-status" for c in daemon.changes())
            if variant == "leadership":
                daemon.config("during-upgrade")
                daemon.leadership(True)
                daemon.wait(lambda: daemon.checkpoint()["data"].get(
                    "leadership-current-" + daemon.checksum), "leadership while upgrading", timeout=2)
                assert not any(row[1] == "leader-elected" for row in daemon.history())
            if variant in ("interrupted", "config-interrupted", "canceled"):
                if variant == "canceled":
                    daemon.stop()
                else:
                    daemon.crash()
                (daemon.root / ("block-" + hook)).unlink()
                daemon.start()
            else:
                (daemon.root / "release").touch()
        failed = variant in ("failure", "config-failure", "interrupted", "config-interrupted")
        finished(daemon, change, "Error" if failed else "Done")
        current = lifecycle(daemon)
        assert current["active-sha256"] == target, current
        assert current["unit-name"] == "spread-test/0", current
        assert current["installed"] and current["started"], current
        assert not current.get("stop-requested"), current
        active = Path(current["active-dir"])
        assert active != original and (active / "state.db").read_text() == "persisted"
        assert (original / "revision").read_text() == "v1"
        if failed:
            assert_fenced(daemon, change, target)
            daemon.stop()
            daemon.start()
            assert_fenced(daemon, change, target)
            return
        completed = [row[1] for row in daemon.history()[start:] if row[0] == "end"]
        assert completed[:1 if variant == "missing" else 2] == (
            ["config-changed"] if variant == "missing" else ["upgrade-charm", "config-changed"]), completed
        if variant != "missing":
            upgrade = next(task for task in daemon.checkpoint()["tasks"].values()
                           if task["kind"] == "run-hook" and task["data"]["hook-name"] == "upgrade-charm")
            assert upgrade["data"]["hook-result"]["status"] == {
                "status": "active", "message": "upgrade-charm"}, upgrade
        if variant in ("queued", "executed", "committed", "config-executed", "config-committed"):
            recover_checkpoint(daemon, change, variant)
        if variant == "missing":
            assert not any(row[1] == "upgrade-charm" for row in daemon.history())
        elif variant == "leadership":
            pairs = [row for row in daemon.history()[start:] if row[0] == "begin"]
            assert pairs[:2] == [["begin", "upgrade-charm", "false", "world"],
                                 ["begin", "config-changed", "true", "during-upgrade"]], pairs
            daemon.wait(lambda: any(row[:2] == ["end", "leader-elected"]
                                    for row in daemon.history()), "deferred election", timeout=2)
        for name in ("install", "start"):
            assert len([row for row in daemon.history() if row[:2] == ["begin", name]]) == 1
        assert not (daemon.root / "overlap").exists()
        # Subsequent ordinary hooks and explicit teardown execute the active revision.
        if variant in ("dispatch", "standalone", "missing", "renamed"):
            if variant == "renamed":
                daemon.stop()
                daemon.start()
            daemon.config("after-upgrade")
            daemon.wait(lambda: any(row == ["end", "config-changed", "true", "after-upgrade"]
                                    for row in daemon.history()), "config on active revision", timeout=2)
            # The matching history record precedes hook commit/task completion.
            daemon.wait(lambda: all(c["status"] == "Done" for c in daemon.changes()), "idle after config", timeout=2)
            stop = daemon.stop_charm()
            finished(daemon, stop)
            remove = daemon.remove_charm()
            finished(daemon, remove)
            assert lifecycle(daemon)["removed"]
            assert Path(lifecycle(daemon)["active-dir"]) == active


run(sys.argv[1])
