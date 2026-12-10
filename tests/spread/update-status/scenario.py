"""Exercise real periodic hooks by advancing only stopped-daemon deadlines."""
from datetime import datetime, timedelta, timezone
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


def expire(daemon):
    """Model overdue downtime without production failpoints or a five-minute sleep."""
    assert daemon.process is None, "checkpoint editing requires a stopped daemon"
    saved = daemon.checkpoint()
    lifecycle(saved)["next-update-status"] = "2000-01-01T00:00:00Z"
    daemon.write("state.json", json.dumps(saved))


def quiet(daemon, expected):
    """Repeated ensure activity must not create a backlog or replay a gated hook."""
    before = records(daemon)
    deadline = time.monotonic() + 2
    while time.monotonic() < deadline:
        assert len(updates(daemon)) == expected, updates(daemon)
        assert records(daemon) == before, daemon.history()
        assert not (daemon.root / "overlap").exists(), "concurrent hooks"
        time.sleep(0.1)


def finished(daemon, change, status="Done"):
    """Observe the real API's terminal outcome for one periodic change."""
    daemon.wait(lambda: any(c["id"] == change and c["status"] == status
                            for c in daemon.changes()), "update-status " + status)


variant = sys.argv[1]
with Daemon(leader=True, dispatch=variant != "standalone") as daemon:
    daemon.install()
    daemon.settled(3)
    daemon.expect([("install", True, "world"), ("leader-elected", True, "world"),
                   ("config-changed", True, "world"), ("start", True, "world")])
    assert not updates(daemon), updates(daemon)
    daemon.config("latest")
    daemon.wait(lambda: ["end", "config-changed", "true", "latest"] in daemon.history(),
                "latest config before update")
    daemon.settled(4)
    daemon.stop()
    # Startup arms a real five-minute deadline. The Go tests check exact timing;
    # advance it here to exercise the shipped daemon's overdue reconciliation.
    saved = daemon.checkpoint()
    due = datetime.fromisoformat(lifecycle(saved)["next-update-status"].replace("Z", "+00:00"))
    assert due > datetime.now(timezone.utc) + timedelta(minutes=4), due
    expire(daemon)
    blocked = variant in ("dispatch", "standalone", "canceled", "interrupted")
    if blocked:
        (daemon.root / "block-update-status").touch()
    elif variant == "failure":
        (daemon.root / "fail-update-status").touch()
    daemon.start()
    daemon.wait(lambda: bool(records(daemon)), "update-status invocation")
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
        daemon.stop()
        assert lifecycle(daemon.checkpoint())["update-status-task"] == task["id"]
        assert updates(daemon)[0]["data"]["hook-result"]["status"] == {
            "status": "active", "message": "update-status"}, updates(daemon)
        # Expire the next deadline to demonstrate recurring work and use of the
        # newly committed configuration, with no catch-up burst after downtime.
        expire(daemon)
        (daemon.root / "block-update-status").unlink()
        daemon.start()
        daemon.wait(lambda: len(updates(daemon)) == 2, "next periodic update")
        second = next(t for t in updates(daemon) if t["id"] != task["id"])
        finished(daemon, second["change"])
        assert records(daemon)[-2:] == [["begin", "update-status", "true", "later"],
                                       ["end", "update-status", "true", "later"]], daemon.history()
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
        expire(daemon)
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
        task["data"]["hook-state"]["step"] = "done" if variant == "executed" else "committed"
        saved["changes"][change].pop("ready-time", None)
        original_due = lifecycle(saved)["next-update-status"]
        if variant == "executed":
            # Success was saved before the lifecycle commit advanced the deadline.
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
        if variant == "committed":
            assert lifecycle(daemon.checkpoint())["next-update-status"] == original_due

    assert not (daemon.root / "overlap").exists(), "concurrent hooks"
