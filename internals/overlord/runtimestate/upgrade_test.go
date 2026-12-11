package runtimestate

import (
	"context"
	"time"

	"github.com/canonical/tc"
	"gopkg.in/tomb.v2"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
	charmRuntime "github.com/SimonRichardson/charmd/internals/runtime"
)

type upgradeSuite struct{}

var _ = tc.InternalSuite(&upgradeSuite{})

// Revision copying must not observe a charm directory being mutated by a hook.
// Verify exclusion in both scheduling directions using the real runner.
func (*upgradeSuite) TestRevisionPreparationAndHooksNeverOverlap(c *tc.C) {
	for _, firstKind := range []string{RunHookTask, PrepareUpgradeTask} {
		st := state.New(nil)
		runner := state.NewTaskRunner(st)
		entered, release := make(chan string, 2), make(chan struct{}, 2)
		run := func(ctx context.Context, kind string) error {
			entered <- kind
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		manager := NewManager(st, runner, runtimeFunc(func(ctx context.Context, _ charmRuntime.Hook) (charmRuntime.Result, error) {
			return charmRuntime.Result{}, run(ctx, RunHookTask)
		}))
		runner.AddHandler(PrepareUpgradeTask, func(_ *state.Task, tomb *tomb.Tomb) error {
			return run(tomb.Context(context.Background()), PrepareUpgradeTask)
		}, nil)
		c.Cleanup(func() { runner.Stop(); manager.Stop() })
		queue := func(kind string) {
			st.Lock()
			defer st.Unlock()
			var task *state.Task
			if kind == RunHookTask {
				previous := st.NewTask("unpack", "Unpacked charm")
				previous.Set("charm-install-path", "/original/charm")
				previous.SetStatus(state.DoneStatus)
				task = InstallTask(st, previous)
			} else {
				task = st.NewTask(kind, "Prepare revision")
			}
			st.NewChange(kind, kind).AddTask(task)
		}
		wait := func(want string) {
			select {
			case got := <-entered:
				c.Check(got, tc.Equals, want)
			case <-time.After(5 * time.Second):
				c.Fatal("task did not enter")
			}
		}
		queue(firstKind)
		c.Assert(runner.Ensure(), tc.IsNil)
		wait(firstKind)
		secondKind := PrepareUpgradeTask
		if firstKind == PrepareUpgradeTask {
			secondKind = RunHookTask
		}
		queue(secondKind)
		c.Assert(runner.Ensure(), tc.IsNil)
		select {
		case <-entered:
			c.Fatal("hook and revision preparation overlapped")
		case <-time.After(20 * time.Millisecond):
		}
		release <- struct{}{}
		runner.Wait()
		c.Assert(runner.Ensure(), tc.IsNil)
		wait(secondKind)
		release <- struct{}{}
		runner.Wait()
	}
}
