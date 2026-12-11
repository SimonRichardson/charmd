"""Require explicit stop, then verify remove status, idempotence, and crash recovery."""
import json
import os
import subprocess
import sys
import time

from harness import Daemon


def tasks(daemon, name):
    return [task for task in daemon.checkpoint()["tasks"].values()
            if task["kind"] == "run-hook" and task["data"]["hook-name"] == name]


def lifecycle(daemon):
    stop = tasks(daemon, "stop")[0]
    return daemon.checkpoint()["data"]["charm-lifecycle-" + stop["data"]["hook-install-task"]]


def records(daemon):
    return [row for row in daemon.history() if row[1] == "remove"]


def finished(daemon, change, status="Done"):
    daemon.wait(lambda: any(c["id"] == change and c["status"] == status
                            for c in daemon.changes()), "change " + status, timeout=2)


def reject_remove(daemon):
    count = len(daemon.changes())
    result = subprocess.run([daemon.binary, "remove", daemon.checksum],
        env={**os.environ, "CHARMD": str(daemon.root)}, capture_output=True, text=True, timeout=2)
    assert result.returncode != 0, result
    assert "must be stopped successfully before removal" in result.stderr, result.stderr
    assert not result.stdout, result.stdout
    assert len(daemon.changes()) == count
    assert not tasks(daemon, "remove")


def quiescent(daemon, remove):
    before, count = daemon.history(), len(daemon.changes())
    daemon.advance(7200)
    daemon.config("after-removal")
    for leader in (False, True):
        daemon.leadership(leader)
        daemon.wait(lambda: daemon.checkpoint()["data"].get(
            "leadership-current-" + daemon.checksum) == leader, "authority after removal", timeout=2)
    if remove is not None:
        assert daemon.remove_charm() == remove
        assert len(tasks(daemon, "remove")) == 1
        assert lifecycle(daemon)["remove-requested"]
    deadline = time.monotonic() + 0.1
    while time.monotonic() < deadline:
        assert daemon.history() == before, daemon.history()
        assert len(daemon.changes()) == count, daemon.changes()
        assert not (daemon.root / "overlap").exists()
        time.sleep(0.01)


def run(variant):
    daemon = Daemon(leader=variant != "unstarted", dispatch=variant not in ("standalone", "missing"),
                    update_status_interval="1m", controlled_clock=True)
    if variant == "unstarted":
        daemon.write("charm-config.yaml", "charms: {}\n")
    with daemon:
        install = daemon.install()
        if variant == "unstarted":
            finished(daemon, install)
        else:
            daemon.settled(3)
            daemon.config("latest")
            daemon.wait(lambda: ["end", "config-changed", "true", "latest"] in daemon.history(),
                        "latest config", timeout=2)
            daemon.settled(4)
        reject_remove(daemon)  # Never implicitly request stop.
        assert not tasks(daemon, "stop")
        if variant == "stop-running":
            (daemon.root / "block-stop").touch()
        elif variant == "stop-failure":
            (daemon.root / "fail-stop").touch()
        stop = daemon.stop_charm()
        if variant == "stop-running":
            daemon.wait(lambda: (daemon.root / "waiting").exists(), "active stop", timeout=2)
            reject_remove(daemon)
            (daemon.root / "release").touch()
        finished(daemon, stop, "Error" if variant == "stop-failure" else "Done")
        if variant == "stop-failure":
            reject_remove(daemon)
            quiescent(daemon, None)
            daemon.stop()
            daemon.start()
            reject_remove(daemon)
            quiescent(daemon, None)
            return
        # Stop and remove use independent current authority, without a new election.
        daemon.leadership(False)
        daemon.wait(lambda: not daemon.checkpoint()["data"].get(
            "leadership-current-" + daemon.checksum, True), "authority before remove", timeout=2)
        if variant == "missing":
            (daemon.root / "charms" / daemon.checksum / "hooks" / "remove").unlink()
        elif variant == "failure":
            (daemon.root / "fail-remove").touch()
        elif variant in ("canceled", "interrupted"):
            (daemon.root / "waiting").unlink(missing_ok=True)
            (daemon.root / "block-remove").touch()
        remove = daemon.remove_charm()
        assert daemon.remove_charm() == remove
        assert daemon.stop_charm() == stop
        if variant in ("canceled", "interrupted"):
            daemon.wait(lambda: (daemon.root / "waiting").exists(), "active remove", timeout=2)
            if variant == "interrupted":
                daemon.crash()
            else:
                daemon.stop()
            before = records(daemon)
            progress = tasks(daemon, "remove")[0]["data"]["hook-state"]
            assert progress["step"] == ("pending" if variant == "interrupted" else "queued"), progress
            (daemon.root / "block-remove").unlink()
            daemon.start()
            finished(daemon, remove, "Error" if variant == "interrupted" else "Done")
            assert len(records(daemon)) == len(before) + (0 if variant == "interrupted" else 2)
        else:
            finished(daemon, remove, "Error" if variant == "failure" else "Done")
        if variant in ("queued", "executed", "committed"):
            daemon.stop()
            saved = daemon.checkpoint()
            original = tasks(daemon, "remove")[0]
            task = saved["tasks"][original["id"]]
            task["status"] = 3  # Doing, before runner completion.
            task.pop("ready-time", None)
            task["data"]["hook-state"]["step"] = {
                "queued": "queued", "executed": "done", "committed": "committed"}[variant]
            if variant == "queued":
                task["data"]["hook-state"]["invocation"] = {}
            journal = saved["data"]["charm-lifecycle-" + task["data"]["hook-install-task"]]
            journal["removed"] = variant == "committed"
            saved["changes"][remove].pop("ready-time", None)
            daemon.write("state.json", json.dumps(saved))
            before = records(daemon)
            daemon.start()
            finished(daemon, remove)
            assert len(records(daemon)) == len(before) + (2 if variant == "queued" else 0)
        current = lifecycle(daemon)
        assert current["stopped"]
        if variant in ("failure", "interrupted"):
            assert not current.get("removed", False)
        else:
            assert current["removed"]
            result = tasks(daemon, "remove")[0]["data"]["hook-result"]
            assert result["status"] == {"status": "terminated", "message": ""}, result
        if variant == "missing":
            assert not records(daemon)
        elif variant == "failure":
            result = tasks(daemon, "remove")[0]["data"]["hook-result"]
            assert result["status"] == {"status": "maintenance",
                "message": "cleaning up prior to charm deletion"}, result
        else:
            value = "world" if variant == "unstarted" else "latest"
            assert records(daemon)[0] == ["begin", "remove", "false", value], daemon.history()
        assert len(tasks(daemon, "stop")) == 1
        assert (daemon.root / "charms" / daemon.checksum).is_dir()
        assert (daemon.root / "charms" / (daemon.checksum + ".charm")).is_file()
        quiescent(daemon, remove)
        before = daemon.history()
        daemon.stop()
        daemon.start()
        quiescent(daemon, remove)
        assert daemon.history() == before


run(sys.argv[1])
