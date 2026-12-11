package runtimestate

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
	charmRuntime "github.com/SimonRichardson/charmd/internals/runtime"
)

type stopSuite struct{}

var _ = tc.InternalSuite(&stopSuite{})

var stopChecksum = strings.Repeat("a", 64)

func newStopFixture(c *tc.C, backend state.Backend, runtime charmRuntime.Runtime) *updateStatusFixture {
	f := newUpdateStatusFixture(c, backend, runtime)
	f.st.Lock()
	f.task.Set("charm-sha256", stopChecksum)
	f.st.Unlock()
	return f
}

func requestStop(c *tc.C, f *hookFixture) *state.Task {
	change, err := f.manager.StopCharm(stopChecksum)
	c.Assert(err, tc.IsNil)
	f.st.Lock()
	defer f.st.Unlock()
	c.Assert(change.Kind(), tc.Equals, "stop-charm")
	c.Assert(change.Tasks(), tc.HasLen, 1)
	return change.Tasks()[0]
}

// Stop owns the lifecycle across changes; queued work drains without charm effects.
func (*stopSuite) TestStopQuiescesQueuedWork(c *tc.C) {
	var calls []charmRuntime.Hook
	f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		calls = append(calls, hook)
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	f.queueConfig("latest")
	f.settleHooks(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	updates := updateStatusTasks(f.st)
	c.Assert(updates, tc.HasLen, 1)
	config := f.queueConfig("quiesced")
	f.st.Lock()
	election := HookTask(f.st, f.task, "leader-elected")
	f.st.NewChange("election", "Queued election").AddTask(election)
	f.st.Unlock()
	stop := requestStop(c, f.hookFixture)
	again := requestStop(c, f.hookFixture)
	c.Check(again, tc.Equals, stop)
	reads := 0
	f.manager.Leadership = func(context.Context, *state.Task) (bool, error) {
		reads++
		return true, nil
	}
	f.settleHooks(c)
	c.Assert(calls, tc.HasLen, 5)
	c.Check(calls[4].Name, tc.Equals, "stop")
	c.Check(calls[4].Config, tc.DeepEquals, map[string]any{"status": "latest"})
	c.Check(calls[4].Leader, tc.Equals, true)
	c.Check(reads, tc.Equals, 1)
	f.st.Lock()
	current, err := f.manager.readLifecycle(f.task.ID())
	for _, task := range []*state.Task{updates[0], config, election} {
		progress, err := readHookState(task)
		c.Assert(err, tc.IsNil)
		c.Check(progress.Skipped, tc.Equals, true)
		c.Check(task.Status(), tc.Equals, state.DoneStatus)
	}
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Check(current.StopRequested, tc.Equals, true)
	c.Check(current.Stopped, tc.Equals, true)
	c.Check(current.Started, tc.Equals, true) // Stop does not undo Juju's Started flag.
	f.now = f.now.Add(24 * time.Hour)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 1)
	c.Check(requestStop(c, f.hookFixture), tc.Equals, stop)
}

// An unstarted installation must not run stop, even if start was already queued.
func (*stopSuite) TestStopBeforeStartup(c *tc.C) {
	for _, queuedStart := range []bool{false, true} {
		var calls []string
		f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			calls = append(calls, hook.Name)
			return charmRuntime.Result{}, nil
		}))
		f.run(c)
		f.queueConfig("initial")
		if queuedStart {
			f.run(c) // Commit config and queue start, without starting it.
		}
		stop := requestStop(c, f.hookFixture)
		f.manager.Leadership = func(context.Context, *state.Task) (bool, error) {
			return false, errors.New("quiesced work must not read services")
		}
		f.settleHooks(c)
		expected := []string{"install"}
		if queuedStart {
			expected = append(expected, "config-changed")
		}
		c.Check(calls, tc.DeepEquals, expected)
		f.st.Lock()
		current, err := f.manager.readLifecycle(f.task.ID())
		progress, progressErr := readHookState(stop)
		c.Check(stop.Status(), tc.Equals, state.DoneStatus)
		f.st.Unlock()
		c.Assert(err, tc.IsNil)
		c.Assert(progressErr, tc.IsNil)
		c.Check(current.Started, tc.Equals, false)
		c.Check(current.Stopped, tc.Equals, true)
		c.Check(progress.Skipped, tc.Equals, true)
	}
}

func (*stopSuite) TestStopWaitsForActiveHook(c *tc.C) {
	for _, active := range []string{"start", "config-changed", "update-status"} {
		entered, release := make(chan struct{}), make(chan struct{})
		blocking := false
		var calls []charmRuntime.Hook
		f := newStopFixture(c, nil, runtimeFunc(func(ctx context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			calls = append(calls, hook)
			if blocking && hook.Name == active {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return charmRuntime.Result{}, ctx.Err()
				}
			}
			return charmRuntime.Result{}, nil
		}))
		if active == "start" {
			f.run(c)
			f.queueConfig("initial")
			f.run(c)
		} else {
			f.start(c)
		}
		blocking = true
		switch active {
		case "config-changed":
			f.queueConfig("in-flight")
		case "update-status":
			f.now = f.now.Add(updateStatusInterval)
			c.Assert(f.manager.Ensure(), tc.IsNil)
		}
		c.Assert(f.runner.Ensure(), tc.IsNil)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			c.Fatal("active hook did not enter")
		}
		stop := requestStop(c, f.hookFixture)
		f.queueConfig("must-not-run")
		c.Assert(f.runner.Ensure(), tc.IsNil)
		f.st.Lock()
		c.Check(stop.Status(), tc.Equals, state.DoStatus)
		f.st.Unlock()
		close(release)
		f.runner.Wait()
		f.settleHooks(c)
		c.Assert(len(calls) > 0, tc.Equals, true)
		last := calls[len(calls)-1]
		c.Check(last.Name, tc.Equals, "stop")
		value := "initial"
		if active == "config-changed" {
			value = "in-flight"
		}
		c.Check(last.Config, tc.DeepEquals, map[string]any{"status": value})
		for _, hook := range calls {
			c.Check(hook.Config["status"] == "must-not-run", tc.Equals, false)
		}
	}
}

// Stop intent arriving during a leadership read must fence execution on its return.
func (*stopSuite) TestStopDuringPreparation(c *tc.C) {
	var calls []string
	f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		calls = append(calls, hook.Name)
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	f.queueConfig("quiesced-during-read")
	f.manager.Leadership = func(_ context.Context, task *state.Task) (bool, error) {
		f.st.Lock()
		var name string
		err := task.Get("hook-name", &name)
		f.st.Unlock()
		if err != nil {
			return false, err
		}
		if name == "config-changed" {
			_, err := f.manager.StopCharm(stopChecksum)
			return true, err
		}
		return true, nil
	}
	f.settleHooks(c)
	c.Check(calls, tc.DeepEquals, []string{"install", "config-changed", "start", "stop"})
}

func (*stopSuite) TestFailureRemainsTerminalAndDoesNotRetry(c *tc.C) {
	var calls []string
	f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		calls = append(calls, hook.Name)
		if hook.Name == "stop" {
			return charmRuntime.Result{}, errors.New("stop failed")
		}
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	stop := requestStop(c, f.hookFixture)
	f.settleHooks(c)
	f.st.Lock()
	c.Check(stop.Status(), tc.Equals, state.ErrorStatus)
	data, err := f.st.MarshalJSON()
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Check(calls, tc.DeepEquals, []string{"install", "config-changed", "start", "stop"})
	restored := restoreHookFixture(c, data, f.task.ID(), runtimeFunc(func(context.Context, charmRuntime.Hook) (charmRuntime.Result, error) {
		c.Error("failed stop or ordinary work was replayed")
		return charmRuntime.Result{}, nil
	}))
	restored.queueConfig("after-restart")
	requestStop(c, restored)
	restored.settleHooks(c)
	c.Assert(restored.manager.Ensure(), tc.IsNil)
	restored.st.Lock()
	current, err := restored.manager.readLifecycle(f.task.ID())
	c.Check(restored.st.Task(stop.ID()).Status(), tc.Equals, state.ErrorStatus)
	restored.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Check(current.StopRequested, tc.Equals, true)
	c.Check(current.Stopped, tc.Equals, false)
}

func (*stopSuite) TestPriorHookErrorBlocksStop(c *tc.C) {
	for _, failed := range []string{"start", "config-changed", "update-status"} {
		fail := false
		var calls []string
		f := newStopFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			calls = append(calls, hook.Name)
			if fail && hook.Name == failed {
				return charmRuntime.Result{}, errors.New("prior hook failed")
			}
			return charmRuntime.Result{}, nil
		}))
		if failed == "start" {
			fail = true
			f.start(c)
		} else {
			f.start(c)
			fail = true
			if failed == "config-changed" {
				f.queueConfig("failed")
			} else {
				f.now = f.now.Add(updateStatusInterval)
				c.Assert(f.manager.Ensure(), tc.IsNil)
			}
			f.settleHooks(c)
		}
		stop := requestStop(c, f.hookFixture)
		f.settleHooks(c)
		f.st.Lock()
		c.Check(stop.Status(), tc.Equals, state.DoStatus)
		f.st.Unlock()
		for _, name := range calls {
			c.Check(name == "stop", tc.Equals, false)
		}
	}
}

func (*stopSuite) TestEveryStopCheckpointRecovers(c *tc.C) {
	backend := &checkpointBackend{}
	f := newStopFixture(c, backend, nil)
	f.start(c)
	backend.snapshots = nil
	stop := requestStop(c, f.hookFixture)
	f.settleHooks(c)
	seen := make(map[hookStep]bool)
	for _, snapshot := range backend.snapshots {
		calls, reads := 0, 0
		restored := restoreHookFixture(c, snapshot, f.task.ID(), runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			c.Check(hook.Name, tc.Equals, "stop")
			calls++
			return charmRuntime.Result{}, nil
		}))
		restored.manager.Leadership = func(context.Context, *state.Task) (bool, error) {
			reads++
			return false, nil
		}
		restoredStop := requestStop(c, restored)
		restored.st.Lock()
		before, err := readHookState(restoredStop)
		restored.st.Unlock()
		c.Assert(err, tc.IsNil)
		seen[before.Step] = true
		restored.queueConfig("after-restart")
		restored.settleHooks(c)
		c.Assert(restored.manager.Ensure(), tc.IsNil)
		restored.st.Lock()
		current, err := restored.manager.readLifecycle(f.task.ID())
		status := restoredStop.Status()
		restored.st.Unlock()
		c.Assert(err, tc.IsNil)
		c.Check(current.StopRequested, tc.Equals, true)
		c.Check(current.StopTask, tc.Equals, stop.ID())
		c.Check(current.Stopped, tc.Equals, before.Step != hookPending)
		if before.Step == hookQueued {
			c.Check(calls, tc.Equals, 1)
			c.Check(reads, tc.Equals, 1)
		} else {
			c.Check(calls, tc.Equals, 0)
			c.Check(reads, tc.Equals, 0)
		}
		if before.Step == hookPending {
			c.Check(status, tc.Equals, state.ErrorStatus)
		} else {
			c.Check(status, tc.Equals, state.DoneStatus)
		}
	}
	c.Check(seen, tc.DeepEquals, map[hookStep]bool{hookQueued: true, hookPending: true, hookDone: true, hookCommitted: true})
}

func (*stopSuite) TestReinstallHasIndependentStopIntent(c *tc.C) {
	f := newStopFixture(c, nil, nil)
	f.start(c)
	first := requestStop(c, f.hookFixture)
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
	second := requestStop(c, f.hookFixture)
	c.Check(second == first, tc.Equals, false)
	f.settleHooks(c)
	f.st.Lock()
	current, err := f.manager.readLifecycle(install.ID())
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Check(current.Started, tc.Equals, true)
	c.Check(current.Stopped, tc.Equals, true)
}

func (*stopSuite) TestInvalidStopDoesNotCreateWork(c *tc.C) {
	f := newStopFixture(c, nil, nil)
	for _, checksum := range []string{"", "bad", strings.Repeat("z", 64), stopChecksum} {
		_, err := f.manager.StopCharm(checksum)
		c.Check(err, tc.NotNil)
	}
	f.st.Lock()
	c.Check(f.st.Changes(), tc.HasLen, 1)
	f.st.Unlock()
	f.start(c)
	f.manager.Stop() // Daemon lifecycle shutdown does not request charm stop.
	_, err := f.manager.StopCharm(stopChecksum)
	c.Check(err, tc.ErrorMatches, "runtime manager is stopped")
	f.st.Lock()
	current, err := f.manager.readLifecycle(f.task.ID())
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Check(current.StopRequested, tc.Equals, false)
}

// Aborting bounded work does not revoke durable teardown intent or start a retry.
func (*stopSuite) TestAbortedStopRetainsIntent(c *tc.C) {
	f := newStopFixture(c, nil, nil)
	f.start(c)
	stop := requestStop(c, f.hookFixture)
	f.st.Lock()
	stop.Change().Abort()
	f.st.Unlock()
	f.queueConfig("after-abort")
	f.settleHooks(c)
	f.now = f.now.Add(24 * time.Hour)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(requestStop(c, f.hookFixture), tc.Equals, stop)
	f.st.Lock()
	current, err := f.manager.readLifecycle(f.task.ID())
	progress, progressErr := readHookState(stop)
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Assert(progressErr, tc.IsNil)
	c.Check(current.StopRequested, tc.Equals, true)
	c.Check(current.Stopped, tc.Equals, false)
	c.Check(progress.Step, tc.Equals, hookQueued)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 0)
}

// Restored known success is committed before stop, even if the runner considers
// stop first. Otherwise a done start could be mistaken for an unstarted charm.
func (*stopSuite) TestStopWaitsForCommitOnlyRecovery(c *tc.C) {
	for _, active := range []string{"start", "config-changed"} {
		backend := &checkpointBackend{}
		armed := active == "start"
		var f *updateStatusFixture
		f = newStopFixture(c, backend, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			if armed && hook.Name == active {
				_, err := f.manager.StopCharm(stopChecksum)
				return charmRuntime.Result{}, err
			}
			return charmRuntime.Result{}, nil
		}))
		backend.snapshots = nil
		f.start(c)
		var activeID string
		if active == "config-changed" {
			armed = true
			backend.snapshots = nil
			config := f.queueConfig("in-flight")
			activeID = config.ID()
			f.settleHooks(c)
		} else {
			f.st.Lock()
			current, err := f.manager.readLifecycle(f.task.ID())
			c.Assert(err, tc.IsNil)
			activeID = current.StartTask
			f.st.Unlock()
		}
		found := false
		for _, snapshot := range backend.snapshots {
			var calls []charmRuntime.Hook
			restored := restoreHookFixture(c, snapshot, f.task.ID(), runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
				calls = append(calls, hook)
				return charmRuntime.Result{}, nil
			}))
			restored.st.Lock()
			candidate := restored.st.Task(activeID)
			current, err := restored.manager.readLifecycle(f.task.ID())
			c.Assert(err, tc.IsNil)
			progress := hookState{}
			if candidate != nil {
				progress, err = readHookState(candidate)
				c.Assert(err, tc.IsNil)
			}
			if !current.StopRequested || progress.Step != hookDone {
				restored.st.Unlock()
				continue
			}
			found = true
			stop := restored.st.Task(current.StopTask)
			c.Check(restored.manager.blocked(stop, nil), tc.Equals, true)
			restored.st.Unlock()
			restored.settleHooks(c)
			c.Assert(calls, tc.HasLen, 1)
			c.Check(calls[0].Name, tc.Equals, "stop")
			value := "initial"
			if active == "config-changed" {
				value = "in-flight"
			}
			c.Check(calls[0].Config, tc.DeepEquals, map[string]any{"status": value})
		}
		c.Check(found, tc.Equals, true)
	}
}
