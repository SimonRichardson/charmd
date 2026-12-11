"""Exercise explicit CLI stop, uniter workload status, and durable crash boundaries."""
import json
import sys
import time

from harness import Daemon


def tasks(daemon, name):
    return sorted((task for task in daemon.checkpoint()["tasks"].values()
                   if task["kind"] == "run-hook" and task["data"]["hook-name"] == name),
                  key=lambda task: int(task["id"]))


def lifecycle(daemon):
    stop = tasks(daemon, "stop")[0]
    return daemon.checkpoint()["data"]["charm-lifecycle-" + stop["data"]["hook-install-task"]]


def records(daemon):
    return [row for row in daemon.history() if row[1] == "stop"]


def finished(daemon, change, status="Done"):
    daemon.wait(lambda: any(c["id"] == change and c["status"] == status
                            for c in daemon.changes()), "stop " + status, timeout=2)


def quiet(daemon, before):
    deadline = time.monotonic() + 0.1
    while time.monotonic() < deadline:
        assert daemon.history() == before, daemon.history()
        assert len(tasks(daemon, "stop")) == 1
        assert not (daemon.root / "overlap").exists(), "concurrent hooks"
        time.sleep(0.01)


def remains_quiescent(daemon, change):
    """Observe source notifications and timer advances after stop, not just a sleep."""
    before = daemon.history()
    count = len(daemon.changes())
    daemon.advance(7200)
    daemon.config("after-stop")
    for leader in (False, True):
        daemon.leadership(leader)
        daemon.wait(lambda: daemon.checkpoint()["data"].get(
            "leadership-current-" + daemon.checksum) == leader, "authority after stop", timeout=2)
    assert daemon.stop_charm() == change
    quiet(daemon, before)
    assert len(daemon.changes()) == count, daemon.changes()
    assert lifecycle(daemon)["stop-requested"]


variant = sys.argv[1]
daemon = Daemon(leader=variant != "unstarted", dispatch=variant not in ("standalone", "missing"),
                update_status_interval="1m", controlled_clock=True)
if variant == "unstarted":
    daemon.write("charm-config.yaml", "charms: {}\n")
elif variant == "active-start":
    (daemon.root / "block-start").touch()

with daemon:
    install = daemon.install()
    if variant == "active-start":
        daemon.wait(lambda: (daemon.root / "waiting").exists(), "active start", timeout=2)
        change = daemon.stop_charm()
        assert not records(daemon)
        daemon.config("quiesced")
        (daemon.root / "release").touch()
        finished(daemon, change)
        assert records(daemon) == [["begin", "stop", "true", "world"],
                                    ["end", "stop", "true", "world"]], daemon.history()
        assert lifecycle(daemon)["started"] and lifecycle(daemon)["stopped"]
    elif variant == "unstarted":
        finished(daemon, install)
        change = daemon.stop_charm()
        finished(daemon, change)
        assert not records(daemon), daemon.history()
        assert not tasks(daemon, "start")
        assert not lifecycle(daemon)["started"] and lifecycle(daemon)["stopped"]
        assert tasks(daemon, "stop")[0]["data"]["hook-state"]["skipped"]
    else:
        daemon.settled(3)
        daemon.config("latest")
        daemon.wait(lambda: ["end", "config-changed", "true", "latest"] in daemon.history(),
                    "latest config", timeout=2)
        daemon.settled(4)
        if variant in ("dispatch", "standalone"):
            (daemon.root / "block-config-changed").touch()
            daemon.config("in-flight")
            daemon.wait(lambda: (daemon.root / "waiting").exists(), "active config", timeout=2)
            daemon.advance(72)
            daemon.wait(lambda: bool(tasks(daemon, "update-status")), "queued status", timeout=2)
            daemon.leadership(False)
            daemon.wait(lambda: not daemon.checkpoint()["data"].get(
                "leadership-current-" + daemon.checksum, True), "leadership loss", timeout=2)
            daemon.leadership(True)
            daemon.wait(lambda: len(tasks(daemon, "leader-elected")) == 2, "queued election", timeout=2)
            daemon.config("quiesced")
            daemon.wait(lambda: len(tasks(daemon, "config-changed")) == 4, "queued config", timeout=2)
            change = daemon.stop_charm()
            assert daemon.stop_charm() == change
            assert not records(daemon), daemon.history()
            (daemon.root / "release").touch()
            finished(daemon, change)
            daemon.settled(9)
            assert records(daemon) == [["begin", "stop", "true", "in-flight"],
                                        ["end", "stop", "true", "in-flight"]], daemon.history()
            assert not any(row[1] == "update-status" or row[3] == "quiesced"
                           for row in daemon.history()), daemon.history()
            for name in ("update-status", "leader-elected", "config-changed"):
                assert tasks(daemon, name)[-1]["data"]["hook-state"]["skipped"], tasks(daemon, name)
        elif variant == "prior-error":
            (daemon.root / "fail-config-changed").touch()
            daemon.config("broken")
            daemon.wait(lambda: any(c["status"] == "Error" for c in daemon.changes()),
                        "prior hook error", timeout=2)
            change = daemon.stop_charm()
            quiet(daemon, daemon.history())
            assert not records(daemon)
            assert not lifecycle(daemon).get("stopped", False)
        else:
            if variant == "missing":
                (daemon.root / "charms" / daemon.checksum / "hooks" / "stop").unlink()
            elif variant == "failure":
                (daemon.root / "fail-stop").touch()
            elif variant in ("canceled", "interrupted"):
                (daemon.root / "block-stop").touch()
            change = daemon.stop_charm()
            if variant in ("canceled", "interrupted"):
                daemon.wait(lambda: (daemon.root / "waiting").exists(), "active stop", timeout=2)
                if variant == "interrupted":
                    daemon.crash()
                else:
                    daemon.stop()
                before = records(daemon)
                progress = tasks(daemon, "stop")[0]["data"]["hook-state"]
                assert progress["step"] == ("pending" if variant == "interrupted" else "queued"), progress
                (daemon.root / "block-stop").unlink()
                daemon.start()
                finished(daemon, change, "Error" if variant == "interrupted" else "Done")
                if variant == "interrupted":
                    assert records(daemon) == before
                else:
                    assert len(records(daemon)) == len(before) + 2
            else:
                finished(daemon, change, "Error" if variant == "failure" else "Done")
            if variant in ("queued", "executed", "committed"):
                daemon.stop()
                saved = daemon.checkpoint()
                stop = tasks(daemon, "stop")[0]
                task = saved["tasks"][stop["id"]]
                task["status"] = 3  # Doing, before runner bookkeeping.
                task.pop("ready-time", None)
                task["data"]["hook-state"]["step"] = {
                    "queued": "queued", "executed": "done", "committed": "committed"}[variant]
                if variant == "queued":
                    task["data"]["hook-state"]["invocation"] = {}
                journal = saved["data"]["charm-lifecycle-" + task["data"]["hook-install-task"]]
                journal["stopped"] = variant == "committed"
                saved["changes"][change].pop("ready-time", None)
                daemon.write("state.json", json.dumps(saved))
                before = records(daemon)
                daemon.start()
                finished(daemon, change)
                if variant == "queued":
                    assert len(records(daemon)) == len(before) + 2
                else:
                    assert records(daemon) == before
            if variant in ("failure", "interrupted"):
                assert not lifecycle(daemon).get("stopped", False)
            else:
                assert lifecycle(daemon)["started"] and lifecycle(daemon)["stopped"]
                result = tasks(daemon, "stop")[0]["data"]["hook-result"]
                assert result["status"]["status"] == "maintenance", result
                assert not result["status"].get("message"), result
            if variant == "missing":
                assert not records(daemon)
            elif variant == "failure":
                result = tasks(daemon, "stop")[0]["data"]["hook-result"]
                assert result["status"] == {"status": "maintenance", "message": "stopping charm software"}, result

    remains_quiescent(daemon, change)
    before = daemon.history()
    daemon.stop()
    daemon.start()
    quiet(daemon, before)
    remains_quiescent(daemon, change)
