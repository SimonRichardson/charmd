package runtimestate

import (
	"context"
	"errors"
	"time"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
	charmRuntime "github.com/SimonRichardson/charmd/internals/runtime"
)

type updateStatusSuite struct{}

var _ = tc.InternalSuite(&updateStatusSuite{})

type updateStatusFixture struct {
	*hookFixture
	now time.Time
}

func newUpdateStatusFixture(c *tc.C, backend state.Backend, runtime charmRuntime.Runtime) *updateStatusFixture {
	if runtime == nil {
		runtime = runtimeFunc(func(context.Context, charmRuntime.Hook) (charmRuntime.Result, error) {
			return charmRuntime.Result{}, nil
		})
	}
	f := &updateStatusFixture{
		hookFixture: newHookFixture(c, backend, runtime),
		now:         time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	f.manager.now = func() time.Time { return f.now }
	return f
}

func (f *updateStatusFixture) start(c *tc.C) {
	f.run(c)
	f.queueConfig("initial")
	f.settleHooks(c)
}

func updateStatusTasks(st *state.State) []*state.Task {
	st.Lock()
	defer st.Unlock()
	var tasks []*state.Task
	for _, task := range st.Tasks() {
		var name string
		if task.Kind() == RunHookTask && task.Get("hook-name", &name) == nil && name == "update-status" {
			tasks = append(tasks, task)
		}
	}
	return tasks
}

type deadlineBackend struct {
	checkpointBackend
	deadlines []time.Duration
}

func (b *deadlineBackend) EnsureBefore(delay time.Duration) {
	b.deadlines = append(b.deadlines, delay)
}

// Deadlines are relative to successful commits, not ensure frequency or downtime.
func (*updateStatusSuite) TestTimingAndSnapshots(c *tc.C) {
	backend := &deadlineBackend{}
	var updates []charmRuntime.Hook
	f := newUpdateStatusFixture(c, backend, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		if hook.Name == "update-status" {
			updates = append(updates, hook)
		}
		return charmRuntime.Result{}, nil
	}))
	c.Assert(f.manager.Ensure(), tc.IsNil)
	f.run(c)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 0)
	f.queueConfig("initial")
	f.settleHooks(c)
	f.now = f.now.Add(updateStatusInterval - time.Second)
	backend.deadlines = nil
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(backend.deadlines, tc.DeepEquals, []time.Duration{time.Second})
	c.Check(updateStatusTasks(f.st), tc.HasLen, 0)
	f.now = f.now.Add(time.Second)
	for range 3 {
		c.Assert(f.manager.Ensure(), tc.IsNil)
	}
	c.Check(updateStatusTasks(f.st), tc.HasLen, 1)

	// New configuration can commit while an update is queued. Use its snapshot
	// when the update actually executes, not the old startup snapshot.
	holdUpdate := true
	f.runner.AddBlocked(func(task *state.Task, _ []*state.Task) bool {
		var name string
		return holdUpdate && task.Get("hook-name", &name) == nil && name == "update-status"
	})
	f.queueConfig("latest")
	f.settleHooks(c)
	c.Check(updates, tc.HasLen, 0)
	holdUpdate = false
	leaderReads := 0
	f.manager.Leadership = func(context.Context, *state.Task) (bool, error) {
		leaderReads++
		return true, nil
	}
	f.run(c)
	c.Assert(updates, tc.HasLen, 1)
	c.Check(updates[0].Config, tc.DeepEquals, map[string]any{"status": "latest"})
	c.Check(updates[0].Leader, tc.Equals, true)
	c.Check(leaderReads, tc.Equals, 1)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 1)
	f.now = f.now.Add(24 * time.Hour)
	for range 3 {
		c.Assert(f.manager.Ensure(), tc.IsNil)
	}
	c.Check(updateStatusTasks(f.st), tc.HasLen, 2)
	f.run(c)
	c.Check(updates, tc.HasLen, 2)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 2)
}

func (*updateStatusSuite) TestStartupFailuresNeverSchedule(c *tc.C) {
	for _, failed := range []string{"install", "config-changed", "start"} {
		f := newUpdateStatusFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			if hook.Name == failed {
				return charmRuntime.Result{}, errors.New("startup failed")
			}
			return charmRuntime.Result{}, nil
		}))
		f.start(c)
		f.now = f.now.Add(24 * time.Hour)
		c.Assert(f.manager.Ensure(), tc.IsNil)
		c.Check(updateStatusTasks(f.st), tc.HasLen, 0, tc.Commentf("failed %s", failed))
	}
}

// A running hook excludes later updates and other hooks across separate changes.
func (*updateStatusSuite) TestNoOverlapOrBacklog(c *tc.C) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	f := newUpdateStatusFixture(c, nil, runtimeFunc(func(ctx context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		if hook.Name == "update-status" {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return charmRuntime.Result{}, ctx.Err()
			}
		}
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Assert(f.runner.Ensure(), tc.IsNil)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		c.Fatal("update-status did not start")
	}
	f.now = f.now.Add(24 * time.Hour)
	for range 3 {
		c.Assert(f.manager.Ensure(), tc.IsNil)
	}
	later := f.queueConfig("later")
	c.Assert(f.runner.Ensure(), tc.IsNil)
	f.st.Lock()
	c.Check(later.Status(), tc.Equals, state.DoStatus)
	f.st.Unlock()
	c.Check(updateStatusTasks(f.st), tc.HasLen, 1)
	close(release)
	f.runner.Wait()
	f.settleHooks(c)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 1)
}

func (*updateStatusSuite) TestFailurePausesUpdatesAndGatesConfig(c *tc.C) {
	f := newUpdateStatusFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		if hook.Name == "update-status" {
			return charmRuntime.Result{}, errors.New("update failed")
		}
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	f.run(c)
	f.now = f.now.Add(24 * time.Hour)
	for range 3 {
		c.Assert(f.manager.Ensure(), tc.IsNil)
	}
	tasks := updateStatusTasks(f.st)
	c.Assert(tasks, tc.HasLen, 1)
	later := f.queueConfig("later")
	f.settleHooks(c)
	f.st.Lock()
	c.Check(tasks[0].Status(), tc.Equals, state.ErrorStatus)
	c.Check(later.Status(), tc.Equals, state.DoStatus)
	f.st.Unlock()
}

func (*updateStatusSuite) TestConfigFailureGatesUpdate(c *tc.C) {
	updates := 0
	f := newUpdateStatusFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		if hook.Name == "config-changed" && hook.Config["status"] == "broken" {
			return charmRuntime.Result{}, errors.New("config failed")
		}
		if hook.Name == "update-status" {
			updates++
		}
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	f.queueConfig("broken")
	f.settleHooks(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	f.run(c)
	f.now = f.now.Add(24 * time.Hour)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 1)
	c.Check(updates, tc.Equals, 0)
}

func (*updateStatusSuite) TestElectionDefersSameQueuedUpdate(c *tc.C) {
	f := newUpdateStatusFixture(c, nil, nil)
	f.start(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	f.manager.Leadership = func(context.Context, *state.Task) (bool, error) {
		return false, &state.Retry{Reason: "election must finish"}
	}
	f.run(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	tasks := updateStatusTasks(f.st)
	c.Assert(tasks, tc.HasLen, 1)
	f.st.Lock()
	progress, err := readHookState(tasks[0])
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Check(progress.Step, tc.Equals, hookQueued)
	f.manager.Leadership = func(context.Context, *state.Task) (bool, error) {
		return true, nil
	}
	f.run(c)
	f.st.Lock()
	c.Check(tasks[0].Status(), tc.Equals, state.DoneStatus)
	f.st.Unlock()
}

func (*updateStatusSuite) TestAbortedUpdatePausesSchedule(c *tc.C) {
	f := newUpdateStatusFixture(c, nil, nil)
	f.start(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	tasks := updateStatusTasks(f.st)
	c.Assert(tasks, tc.HasLen, 1)
	f.st.Lock()
	tasks[0].Change().Abort()
	f.st.Unlock()
	f.run(c)
	f.now = f.now.Add(24 * time.Hour)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(f.st), tc.HasLen, 1)
}

// Restore every real checkpoint, including queued, uncertain, done and committed.
func (*updateStatusSuite) TestCheckpointRecovery(c *tc.C) {
	backend := &checkpointBackend{}
	f := newUpdateStatusFixture(c, backend, nil)
	f.start(c)
	f.now = f.now.Add(updateStatusInterval)
	backend.snapshots = nil
	c.Assert(f.manager.Ensure(), tc.IsNil)
	f.run(c)
	seen := make(map[hookStep]bool)
	for _, snapshot := range backend.snapshots {
		calls, leadershipReads := 0, 0
		restored := restoreHookFixture(c, snapshot, f.task.ID(), runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			c.Check(hook.Name, tc.Equals, "update-status")
			calls++
			return charmRuntime.Result{}, nil
		}))
		now := f.now.Add(time.Hour)
		restored.manager.now = func() time.Time { return now }
		restored.manager.Leadership = func(context.Context, *state.Task) (bool, error) {
			leadershipReads++
			return true, nil
		}
		tasks := updateStatusTasks(restored.st)
		c.Assert(tasks, tc.HasLen, 1)
		task := tasks[0]
		restored.st.Lock()
		before, err := readHookState(task)
		alreadyDone := task.Status() == state.DoneStatus
		current, lifecycleErr := restored.manager.readLifecycle(f.task.ID())
		savedDeadline := current.NextUpdateStatus
		restored.st.Unlock()
		c.Assert(err, tc.IsNil)
		c.Assert(lifecycleErr, tc.IsNil)
		seen[before.Step] = true
		// An expired deadline cannot bypass a hook's unfinished bookkeeping.
		if !alreadyDone {
			c.Assert(restored.manager.Ensure(), tc.IsNil)
			c.Check(updateStatusTasks(restored.st), tc.HasLen, 1)
		}
		restored.run(c)
		restored.st.Lock()
		current, err = restored.manager.readLifecycle(f.task.ID())
		status := task.Status()
		restored.st.Unlock()
		c.Assert(err, tc.IsNil)
		switch before.Step {
		case hookQueued:
			c.Check(calls, tc.Equals, 1)
			c.Check(leadershipReads, tc.Equals, 1)
			c.Check(status, tc.Equals, state.DoneStatus)
			c.Check(current.NextUpdateStatus.Equal(now.Add(updateStatusInterval)), tc.Equals, true)
		case hookPending:
			c.Check(calls, tc.Equals, 0)
			c.Check(status, tc.Equals, state.ErrorStatus)
			c.Assert(restored.manager.Ensure(), tc.IsNil)
			c.Check(updateStatusTasks(restored.st), tc.HasLen, 1)
		default:
			c.Check(calls, tc.Equals, 0)
			c.Check(leadershipReads, tc.Equals, 0)
			c.Check(status, tc.Equals, state.DoneStatus)
			if before.Step == hookCommitted {
				c.Check(current.NextUpdateStatus.Equal(savedDeadline), tc.Equals, true)
			} else {
				c.Check(current.NextUpdateStatus.Equal(now.Add(updateStatusInterval)), tc.Equals, true)
			}
		}
	}
	c.Check(seen, tc.DeepEquals, map[hookStep]bool{hookQueued: true, hookPending: true, hookDone: true, hookCommitted: true})
}

func (*updateStatusSuite) TestDeadlineSurvivesRestart(c *tc.C) {
	f := newUpdateStatusFixture(c, nil, nil)
	f.start(c)
	f.st.Lock()
	data, err := f.st.MarshalJSON()
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	restored := restoreHookFixture(c, data, f.task.ID(), runtimeFunc(func(context.Context, charmRuntime.Hook) (charmRuntime.Result, error) {
		return charmRuntime.Result{}, nil
	}))
	now := f.now.Add(4 * time.Minute)
	restored.manager.now = func() time.Time { return now }
	c.Assert(restored.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(restored.st), tc.HasLen, 0)
	now = now.Add(time.Minute)
	c.Assert(restored.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(restored.st), tc.HasLen, 1)
}

func (*updateStatusSuite) TestLegacyDeadlineInitializesOnce(c *tc.C) {
	f := newUpdateStatusFixture(c, nil, nil)
	f.start(c)
	f.st.Lock()
	current, err := f.manager.readLifecycle(f.task.ID())
	current.NextUpdateStatus = time.Time{}
	f.st.Set("charm-lifecycle-"+f.task.ID(), current)
	data, marshalErr := f.st.MarshalJSON()
	f.st.Unlock()
	c.Assert(err, tc.IsNil)
	c.Assert(marshalErr, tc.IsNil)
	restored := restoreHookFixture(c, data, f.task.ID(), runtimeFunc(func(context.Context, charmRuntime.Hook) (charmRuntime.Result, error) {
		return charmRuntime.Result{}, nil
	}))
	now := f.now.Add(24 * time.Hour)
	restored.manager.now = func() time.Time { return now }
	c.Assert(restored.manager.Ensure(), tc.IsNil)
	now = now.Add(time.Minute)
	c.Assert(restored.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(restored.st), tc.HasLen, 0)
	now = now.Add(4 * time.Minute)
	c.Assert(restored.manager.Ensure(), tc.IsNil)
	c.Check(updateStatusTasks(restored.st), tc.HasLen, 1)
}

// Both future scheduling and queued execution must respect replacement installs.
func (*updateStatusSuite) TestSupersededInstallationIsSkipped(c *tc.C) {
	updates := 0
	f := newUpdateStatusFixture(c, nil, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		if hook.Name == "update-status" {
			updates++
		}
		return charmRuntime.Result{}, nil
	}))
	f.start(c)
	f.now = f.now.Add(updateStatusInterval)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	f.st.Lock()
	previous := f.task.WaitTasks()[0]
	replacement := InstallTask(f.st, previous)
	replacement.Set("charm-install-path", "/replacement/charm")
	replacement.SetStatus(state.DoneStatus)
	f.st.NewChange("install", "Replacement install").AddTask(replacement)
	f.st.Unlock()
	f.run(c)
	c.Check(updates, tc.Equals, 0)
	f.now = f.now.Add(24 * time.Hour)
	c.Assert(f.manager.Ensure(), tc.IsNil)
	tasks := updateStatusTasks(f.st)
	c.Assert(tasks, tc.HasLen, 1)
	f.st.Lock()
	c.Check(tasks[0].Status(), tc.Equals, state.DoneStatus)
	f.st.Unlock()
}
