package runtimestate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
	charmRuntime "github.com/SimonRichardson/charmd/internals/runtime"
)

type removeSuite struct{}

var _ = tc.InternalSuite(&removeSuite{})

func requestRemove(c *tc.C, f *hookFixture) *state.Task {
	change, err := f.manager.RemoveCharm(stopChecksum)
	c.Assert(err, tc.IsNil)
	f.st.Lock()
	defer f.st.Unlock()
	c.Assert(change.Kind(), tc.Equals, "remove-charm")
	c.Assert(change.Tasks(), tc.HasLen, 1)
	return change.Tasks()[0]
}

// Acceptance must be side-effect free until an explicit stop has fully completed.
func (*removeSuite) TestRequiresSuccessfulExplicitStop(c *tc.C) {
	for _, phase := range []string{"not-requested", "queued", "running", "failed", "aborted", "committed-but-not-done"} {
		f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			if phase == "failed" && hook.Name == "stop" {
				return charmRuntime.Result{}, errors.New("stop failed")
			}
			return charmRuntime.Result{}, nil
		}))
		f.start(c)
		if phase != "not-requested" {
			stop := requestStop(c, f.hookFixture)
			switch phase {
			case "failed":
				f.settleHooks(c)
			case "running", "committed-but-not-done":
				f.st.Lock()
				stop.SetStatus(state.DoingStatus)
				step := hookPending
				if phase == "committed-but-not-done" {
					step = hookCommitted
					current, err := f.manager.readLifecycle(f.task.ID())
					c.Assert(err, tc.IsNil)
					current.Stopped = true
					f.st.Set("charm-lifecycle-"+f.task.ID(), current)
				}
				stop.Set("hook-state", hookState{Step: step})
				f.st.Unlock()
			case "aborted":
				f.st.Lock()
				stop.Change().Abort()
				f.st.Unlock()
			}
		}
		f.st.Lock()
		before, err := f.st.MarshalJSON()
		f.st.Unlock()
		c.Assert(err, tc.IsNil)
		_, err = f.manager.RemoveCharm(stopChecksum)
		c.Check(err, tc.ErrorMatches, ".*must be stopped successfully before removal", tc.Commentf("phase %s", phase))
		f.st.Lock()
		after, err := f.st.MarshalJSON()
		f.st.Unlock()
		c.Assert(err, tc.IsNil)
		var beforeState, afterState map[string]any
		c.Assert(json.Unmarshal(before, &beforeState), tc.IsNil)
		c.Assert(json.Unmarshal(after, &afterState), tc.IsNil)
		// Notices are serialized in unspecified map order; all journal data and
		// identity counters must be unchanged by a rejected request.
		delete(beforeState, "notices")
		delete(afterState, "notices")
		c.Check(afterState, tc.DeepEquals, beforeState, tc.Commentf("phase %s", phase))
	}
}

func (*removeSuite) TestRemoveUsesStoppedInstallationAndFreshLeadership(c *tc.C) {
	var calls []charmRuntime.Hook
	f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		calls = append(calls, hook)
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	f.queueConfig("latest")
	f.settleHooks(c)
	stop := requestStop(c, f.hookFixture)
	f.settleHooks(c)
	config := f.queueConfig("must-not-run")
	f.st.Lock()
	election := HookTask(f.st, f.task, "leader-elected")
	f.st.NewChange("election", "Stale election").AddTask(election)
	f.st.Unlock()
	remove := requestRemove(c, f.hookFixture)
	c.Check(requestRemove(c, f.hookFixture), tc.Equals, remove)
	reads := 0
	f.manager.Leadership = func(context.Context, *state.Task) (bool, error) { reads++; return true, nil }
	f.settleHooks(c)
	c.Assert(calls, tc.HasLen, 6)
	c.Check(calls[4].Name, tc.Equals, "stop")
	c.Check(calls[5].Name, tc.Equals, "remove")
	c.Check(calls[5].Config, tc.DeepEquals, map[string]any{"status": "latest"})
	c.Check(calls[5].Leader, tc.Equals, true)
	c.Check(reads, tc.Equals, 1)
	f.st.Lock()
	current, err := f.manager.readLifecycle(f.task.ID())
	c.Assert(err, tc.IsNil)
	c.Check(current.Started && current.Stopped && current.Removed, tc.Equals, true)
	c.Check(current.StopRequested && current.RemoveRequested, tc.Equals, true)
	c.Check(current.RemoveTask, tc.Equals, remove.ID())
	c.Check(current.StopTask, tc.Equals, stop.ID())
	c.Check(remove.WaitTasks(), tc.DeepEquals, []*state.Task{stop})
	c.Check(remove.Status(), tc.Equals, state.DoneStatus)
	for _, task := range []*state.Task{config, election} {
		progress, err := readHookState(task)
		c.Assert(err, tc.IsNil)
		c.Check(progress.Skipped, tc.Equals, true)
	}
	f.st.Unlock()
	c.Check(requestStop(c, f.hookFixture), tc.Equals, stop)
	f.queueConfig("after-removal")
	f.settleHooks(c)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(calls, tc.HasLen, 6)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 0)
}

func (*removeSuite) TestUnstartedInstallationRequiresSkippedStop(c *tc.C) {
	var calls []string
	f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		calls = append(calls, hook.Name)
		return charmRuntime.Result{}, nil
	}))
	f.run(c)
	stop := requestStop(c, f.hookFixture)
	f.settleHooks(c)
	remove := requestRemove(c, f.hookFixture)
	f.settleHooks(c)
	c.Check(calls, tc.DeepEquals, []string{"install", "remove"})
	f.st.Lock()
	current, err := f.manager.readLifecycle(f.task.ID())
	c.Assert(err, tc.IsNil)
	progress, err := readHookState(stop)
	c.Assert(err, tc.IsNil)
	c.Check(progress.Skipped, tc.Equals, true)
	c.Check(current.Started, tc.Equals, false)
	c.Check(current.Stopped && current.Removed, tc.Equals, true)
	c.Check(remove.Status(), tc.Equals, state.DoneStatus)
	f.st.Unlock()
}

// Replay every actual checkpoint on both sides of remove's execution and commit.
func (*removeSuite) TestEveryRemoveCheckpointRecovers(c *tc.C) {
	backend := &checkpointBackend{}
	f := newStopFixture(c, backend, nil)
	f.start(c)
	requestStop(c, f.hookFixture)
	f.settleHooks(c)
	backend.snapshots = nil
	remove := requestRemove(c, f.hookFixture)
	f.settleHooks(c)
	seen := make(map[hookStep]bool)
	for _, snapshot := range backend.snapshots {
		calls, reads := 0, 0
		restored := restoreHookFixture(c, snapshot, f.task.ID(), runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			c.Check(hook.Name, tc.Equals, "remove")
			c.Check(hook.Config, tc.DeepEquals, map[string]any{"status": "initial"})
			calls++
			return charmRuntime.Result{}, nil
		}))
		restored.manager.Leadership = func(context.Context, *state.Task) (bool, error) { reads++; return false, nil }
		restoredRemove := requestRemove(c, restored)
		c.Check(restoredRemove.ID(), tc.Equals, remove.ID())
		restored.st.Lock()
		before, err := readHookState(restoredRemove)
		c.Assert(err, tc.IsNil)
		restored.st.Unlock()
		seen[before.Step] = true
		restored.queueConfig("after-restart")
		restored.settleHooks(c)
		restored.st.Lock()
		current, err := restored.manager.readLifecycle(f.task.ID())
		c.Assert(err, tc.IsNil)
		c.Check(current.RemoveRequested && current.StopRequested && current.Stopped, tc.Equals, true)
		c.Check(current.Removed, tc.Equals, before.Step != hookPending)
		if before.Step == hookPending {
			c.Check(restoredRemove.Status(), tc.Equals, state.ErrorStatus)
		} else {
			c.Check(restoredRemove.Status(), tc.Equals, state.DoneStatus)
		}
		restored.st.Unlock()
		wantCalls := 0
		if before.Step == hookQueued {
			wantCalls = 1
		}
		c.Check(calls, tc.Equals, wantCalls)
		c.Check(reads, tc.Equals, wantCalls) // Commit-only recovery never reads services.
	}
	c.Check(seen, tc.DeepEquals, map[hookStep]bool{hookQueued: true, hookPending: true, hookDone: true, hookCommitted: true})
}

func (*removeSuite) TestFailureAndAbortRetainIntentAcrossRestart(c *tc.C) {
	for _, abort := range []bool{false, true} {
		f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			if hook.Name == "remove" {
				return charmRuntime.Result{}, errors.New("remove failed")
			}
			return charmRuntime.Result{}, nil
		}))
		f.start(c)
		stop := requestStop(c, f.hookFixture)
		f.settleHooks(c)
		remove := requestRemove(c, f.hookFixture)
		if abort {
			f.st.Lock()
			remove.Change().Abort()
			f.st.Unlock()
		}
		f.settleHooks(c)
		f.st.Lock()
		data, err := f.st.MarshalJSON()
		c.Assert(err, tc.IsNil)
		c.Check(remove.Change().Status().Ready(), tc.Equals, true)
		c.Check(stop.Status(), tc.Equals, state.DoneStatus)
		f.st.Unlock()
		restored := restoreHookFixture(c, data, f.task.ID(), runtimeFunc(func(context.Context, charmRuntime.Hook) (charmRuntime.Result, error) {
			c.Error("failed or aborted removal was replayed")
			return charmRuntime.Result{}, nil
		}))
		c.Check(requestRemove(c, restored).ID(), tc.Equals, remove.ID())
		restored.queueConfig("after-restart")
		restored.settleHooks(c)
		restored.st.Lock()
		current, err := restored.manager.readLifecycle(f.task.ID())
		c.Assert(err, tc.IsNil)
		c.Check(current.RemoveRequested && current.StopRequested && current.Stopped, tc.Equals, true)
		c.Check(current.Removed, tc.Equals, false)
		restored.st.Unlock()
	}
}

func (*removeSuite) TestInvalidRemoveAndReinstallIdentity(c *tc.C) {
	f := newStopFixture(c, nil, nil)
	for _, checksum := range []string{"", "bad", strings.Repeat("z", 64), stopChecksum} {
		_, err := f.manager.RemoveCharm(checksum)
		c.Check(err, tc.NotNil)
	}
	f.start(c)
	requestStop(c, f.hookFixture)
	f.settleHooks(c)
	first := requestRemove(c, f.hookFixture)
	f.settleHooks(c)
	f.st.Lock()
	unpack := f.st.NewTask("unpack", "New installation")
	unpack.Set("charm-install-path", "/new/charm")
	unpack.Set("charm-sha256", stopChecksum)
	unpack.SetStatus(state.DoneStatus)
	install := InstallTask(f.st, unpack)
	f.st.NewChange("install", "Reinstall charm").AddTask(install)
	f.task = install
	f.st.Unlock()
	f.start(c)
	_, err := f.manager.RemoveCharm(stopChecksum)
	c.Check(err, tc.ErrorMatches, ".*must be stopped successfully before removal")
	requestStop(c, f.hookFixture)
	f.settleHooks(c)
	second := requestRemove(c, f.hookFixture)
	c.Check(second == first, tc.Equals, false)
	f.settleHooks(c)
	f.manager.Stop()
	_, err = f.manager.RemoveCharm(stopChecksum)
	c.Check(err, tc.ErrorMatches, "runtime manager is stopped")
}
