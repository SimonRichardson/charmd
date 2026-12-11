package leadershipapi

import (
	"context"
	"errors"
	"strings"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/internals/overlord/runtimestate"
	"github.com/SimonRichardson/charmd/internals/overlord/state"
	charmRuntime "github.com/SimonRichardson/charmd/internals/runtime"
)

type stopSuite struct{}

var _ = tc.InternalSuite(&stopSuite{})

// Teardown still reads current authority, without synthesizing a new election first.
func (*stopSuite) TestTeardownReadsLeadershipWithoutNewElections(c *tc.C) {
	st := state.New(nil)
	runner := state.NewTaskRunner(st)
	defer runner.Stop()
	var calls []charmRuntime.Hook
	runtime := runtimestate.NewManager(st, runner, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		calls = append(calls, hook)
		return charmRuntime.Result{}, nil
	}))
	client := &fakeClient{}
	manager := NewManager(st, runner, client)
	defer manager.Stop()
	runtime.Leadership = manager.HookLeadership
	checksum := strings.Repeat("a", 64)
	st.Lock()
	install := installation(st, checksum)
	st.Unlock()
	settle(c, manager, runner)
	st.Lock()
	configHook(st, install)
	st.Unlock()
	settle(c, manager, runner)
	client.set(true, nil)
	_, err := runtime.StopCharm(checksum)
	c.Assert(err, tc.IsNil)
	settle(c, manager, runner)
	c.Assert(calls, tc.HasLen, 4)
	c.Check(calls[3].Name, tc.Equals, "stop")
	c.Check(calls[3].Leader, tc.Equals, true)
	_, err = runtime.RemoveCharm(checksum)
	c.Assert(err, tc.IsNil)
	settle(c, manager, runner)
	c.Assert(calls, tc.HasLen, 5)
	c.Check(calls[4].Name, tc.Equals, "remove")
	c.Check(calls[4].Leader, tc.Equals, true)
	for _, leader := range []bool{false, true} {
		client.set(leader, nil)
		manager.changed(checksum)
		settle(c, manager, runner)
	}
	c.Check(calls, tc.HasLen, 5)
	st.Lock()
	c.Check(st.Changes(), tc.HasLen, 4)
	st.Unlock()
}

// Existing current-epoch election errors retain their gate, like other hook errors.
func (*stopSuite) TestFailedElectionBlocksStopUntilAuthorityLost(c *tc.C) {
	st := state.New(nil)
	runner := state.NewTaskRunner(st)
	defer runner.Stop()
	var calls []string
	runtime := runtimestate.NewManager(st, runner, runtimeFunc(func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		calls = append(calls, hook.Name)
		if hook.Name == "leader-elected" {
			return charmRuntime.Result{}, errors.New("election failed")
		}
		return charmRuntime.Result{}, nil
	}))
	client := &fakeClient{}
	manager := NewManager(st, runner, client)
	defer manager.Stop()
	runtime.Leadership = manager.HookLeadership
	checksum := strings.Repeat("a", 64)
	st.Lock()
	install := installation(st, checksum)
	st.Unlock()
	settle(c, manager, runner)
	st.Lock()
	configHook(st, install)
	st.Unlock()
	settle(c, manager, runner)
	client.set(true, nil)
	manager.changed(checksum)
	settle(c, manager, runner)
	change, err := runtime.StopCharm(checksum)
	c.Assert(err, tc.IsNil)
	settle(c, manager, runner)
	c.Check(calls, tc.DeepEquals, []string{"install", "config-changed", "start", "leader-elected"})
	st.Lock()
	c.Check(change.Tasks()[0].Status(), tc.Equals, state.DoStatus)
	st.Unlock()
	client.set(false, nil)
	manager.changed(checksum)
	settle(c, manager, runner)
	c.Check(calls, tc.DeepEquals, []string{"install", "config-changed", "start", "leader-elected", "stop"})
}
