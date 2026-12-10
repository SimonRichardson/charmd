"""Exercise Juju's nominal intervals instantly with a test-only controlled clock."""
import json
import sys
import time

from harness import Daemon


def updates(daemon):
    """Return durable update tasks, including incomplete or failed work."""
    return [task for task in daemon.checkpoint()["tasks"].values()
            if task["kind"] == "run-hook" and task["data"]["hook-name"] == "update-status"]


def lifecycle(saved):
    """Find the generated charm's startup and periodic journal."""
    start = next(task for task in saved["tasks"].values()
                 if task["kind"] == "run-hook" and task["data"]["hook-name"] == "start")
    return saved["data"]["charm-lifecycle-" + start["data"]["hook-install-task"]]


def records(daemon):
    """Ignore source re-notifications on restart, but count every update invocation."""
    return [row for row in daemon.history() if row[1] == "update-status"]


def quiet(daemon, expected):
    """Repeated ensure activity must not create a backlog or replay a gated hook."""
    before = records(daemon)
    deadline = time.monotonic() + 0.1
    while time.monotonic() < deadline:
        assert len(updates(daemon)) == expected, updates(daemon)
        assert records(daemon) == before, daemon.history()
        assert not (daemon.root / "overlap").exists(), "concurrent hooks"
        time.sleep(0.01)


def finished(daemon, change, status="Done"):
    """Observe the real API's terminal outcome for one periodic change."""
    daemon.wait(lambda: any(c["id"] == change and c["status"] == status
                            for c in daemon.changes()), "update-status " + status)


variant = sys.argv[1]
with Daemon(leader=True, dispatch=variant != "standalone", update_status_interval="1m",
            controlled_clock=True) as daemon:
    daemon.install()
    daemon.settled(3)
    daemon.expect([("install", True, "world"), ("leader-elected", True, "world"),
                   ("config-changed", True, "world"), ("start", True, "world")])
    assert not updates(daemon), updates(daemon)
    daemon.config("latest")
    daemon.wait(lambda: ["end", "config-changed", "true", "latest"] in daemon.history(),
                "latest config before update")
    daemon.settled(4)
    if variant == "idle":
        # Tick while an ordinary hook is active, then queue another ordinary
        # hook. It must run first and consume the tick selected for that hook.
        (daemon.root / "block-config-changed").touch()
        daemon.config("busy")
        daemon.wait(lambda: (daemon.root / "waiting").exists(), "active config hook")
        daemon.advance(72)
        daemon.wait(lambda: len(updates(daemon)) == 1, "queued idle update", timeout=2)
        idle_task = updates(daemon)[0]
        before_changes = len(daemon.changes())
        daemon.config("after-idle")
        daemon.wait(lambda: len(daemon.changes()) > before_changes, "second config hook")
        (daemon.root / "release").touch()
        daemon.wait(lambda: ["end", "config-changed", "true", "after-idle"] in daemon.history(),
                    "ordinary work before idle update")
        finished(daemon, idle_task["change"])
        assert not records(daemon), daemon.history()
        quiet(daemon, 1)
        daemon.advance(72)
        daemon.wait(lambda: bool(records(daemon)), "next idle timer tick", timeout=2)
        next_task = next(t for t in updates(daemon) if t["id"] != idle_task["id"])
        finished(daemon, next_task["change"])
        assert records(daemon) == [["begin", "update-status", "true", "after-idle"],
                                   ["end", "update-status", "true", "after-idle"]], daemon.history()
        quiet(daemon, 2)
        sys.exit(0)  # The context manager still stops and reaps the daemon.
    blocked = variant in ("dispatch", "standalone", "canceled", "interrupted")
    if blocked:
        (daemon.root / "block-update-status").touch()
    elif variant == "failure":
        (daemon.root / "fail-update-status").touch()
    # Advance past the entire 48-72s jitter window without a real-time sleep.
    # Production interval validation, jitter, and reconciliation remain intact.
    daemon.advance(72)
    daemon.wait(lambda: bool(records(daemon)), "update-status invocation", timeout=2)
    task = updates(daemon)[0]
    change = task["change"]

    if blocked:
        daemon.wait(lambda: (daemon.root / "waiting").exists(), "active update-status gate")
        assert records(daemon) == [["begin", "update-status", "true", "latest"]], daemon.history()
        quiet(daemon, 1)

    if variant in ("dispatch", "standalone"):
        before_changes = len(daemon.changes())
        daemon.config("later")
        daemon.wait(lambda: len(daemon.changes()) > before_changes, "queued config during update")
        quiet(daemon, 1)
        assert not any(row[1] == "config-changed" and row[3] == "later"
                       for row in daemon.history()), daemon.history()
        (daemon.root / "release").touch()
        finished(daemon, change)
        daemon.wait(lambda: ["end", "config-changed", "true", "later"] in daemon.history(),
                    "config after update")
        assert records(daemon) == [["begin", "update-status", "true", "latest"],
                                   ["end", "update-status", "true", "latest"]], daemon.history()
        quiet(daemon, 1)
        assert lifecycle(daemon.checkpoint())["update-status-task"] == task["id"]
        assert updates(daemon)[0]["data"]["hook-result"]["status"] == {
            "status": "active", "message": "update-status"}, updates(daemon)
        # The next timer tick, not hook completion, drives recurring work.
        (daemon.root / "block-update-status").unlink()
        daemon.advance(72)
        daemon.wait(lambda: len(updates(daemon)) == 2, "next periodic update", timeout=2)
        second = next(t for t in updates(daemon) if t["id"] != task["id"])
        finished(daemon, second["change"])
        assert records(daemon)[-2:] == [["begin", "update-status", "true", "later"],
                                       ["end", "update-status", "true", "later"]], daemon.history()
        quiet(daemon, 2)
        # Timer debt is not durable. Even an expired historical prototype
        # deadline must not fire an update immediately after restart.
        daemon.stop()
        saved = daemon.checkpoint()
        lifecycle(saved)["next-update-status"] = "2000-01-01T00:00:00Z"
        daemon.write("state.json", json.dumps(saved))
        daemon.start()
        quiet(daemon, 2)
    elif variant in ("canceled", "interrupted"):
        if variant == "interrupted":
            daemon.crash()
        else:
            daemon.stop()
        before = records(daemon)
        progress = updates(daemon)[0]["data"]["hook-state"]
        assert progress["step"] == ("pending" if variant == "interrupted" else "queued"), progress
        (daemon.root / "block-update-status").unlink()
        daemon.start()
        finished(daemon, change, "Error" if variant == "interrupted" else "Done")
        if variant == "interrupted":
            assert records(daemon) == before, daemon.history()
            daemon.config("after-error")
            quiet(daemon, 1)
            assert not any(row[3] == "after-error" for row in daemon.history()), daemon.history()
        else:
            assert records(daemon) == before + [["begin", "update-status", "true", "latest"],
                                                ["end", "update-status", "true", "latest"]], daemon.history()
            quiet(daemon, 1)
    elif variant == "failure":
        finished(daemon, change, "Error")
        assert records(daemon) == [["begin", "update-status", "true", "latest"]], daemon.history()
        daemon.stop()
        daemon.start()
        daemon.config("after-error")
        quiet(daemon, 1)
        assert not any(row[3] == "after-error" for row in daemon.history()), daemon.history()
    else:
        finished(daemon, change)
        daemon.stop()
        saved = daemon.checkpoint()
        task = saved["tasks"][task["id"]]
        task["status"] = 3  # Doing: interrupted before task-runner bookkeeping.
        task.pop("ready-time", None)
        task["data"]["hook-state"]["step"] = {
            "queued": "queued", "executed": "done", "committed": "committed"}[variant]
        if variant == "queued":
            # An unprepared idle opportunity loses its tick on restart. This
            # differs from recognized cancellation's durable queued invocation.
            task["data"]["hook-state"]["invocation"] = {}
        saved["changes"][change].pop("ready-time", None)
        lifecycle(saved)["next-update-status"] = "2000-01-01T00:00:00Z"
        daemon.write("state.json", json.dumps(saved))
        before = records(daemon)
        daemon.start()
        finished(daemon, change)
        daemon.config("after-recovery")
        daemon.wait(lambda: ["end", "config-changed", "true", "after-recovery"] in daemon.history(),
                    "configuration after commit-only recovery")
        quiet(daemon, 1)
        assert records(daemon) == before, daemon.history()
        restored = updates(daemon)[0]
        assert restored["data"]["hook-state"]["step"] == "committed", restored

    assert not (daemon.root / "overlap").exists(), "concurrent hooks"
