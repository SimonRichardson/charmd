package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/internals/charmapi"
	"github.com/SimonRichardson/charmd/internals/config"
	"github.com/SimonRichardson/charmd/internals/configapi"
	"github.com/SimonRichardson/charmd/internals/leadershipapi"
	"github.com/SimonRichardson/charmd/internals/overlord"
	"github.com/SimonRichardson/charmd/internals/overlord/charmstate"
	"github.com/SimonRichardson/charmd/internals/overlord/runtimestate"
	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

func Test(t *testing.T) { tc.InternalTestingT(t) }

type daemonSuite struct{}

var _ = tc.InternalSuite(&daemonSuite{})

func (s *daemonSuite) TestHealth(c *tc.C) {
	d := New(nil)
	recorder := httptest.NewRecorder()
	d.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health", nil))

	c.Check(recorder.Code, tc.Equals, http.StatusOK)
	c.Check(recorder.Body.Len(), tc.Equals, 0)
}

func (s *daemonSuite) TestReadinessLifecycle(c *tc.C) {
	d := New(nil)

	assertReadinessStatus(c, d, http.StatusServiceUnavailable)
	d.Start()
	assertReadinessStatus(c, d, http.StatusOK)
	d.Stop()
	assertReadinessStatus(c, d, http.StatusServiceUnavailable)
}

func (s *daemonSuite) TestPostCharmsCreatesInstallChange(c *tc.C) {
	o := newOverlord(c)
	defer o.Stop()
	d := New(o)
	recorder := httptest.NewRecorder()
	body := `{"action":"install",` +
		`"sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/charms", bytes.NewBufferString(body))
	d.Handler().ServeHTTP(recorder, req)

	c.Assert(recorder.Code, tc.Equals, http.StatusAccepted)

	var response struct {
		Type   string `json:"type"`
		Change string `json:"change"`
	}
	c.Assert(json.NewDecoder(recorder.Body).Decode(&response), tc.IsNil)

	c.Check(response.Type, tc.Equals, "async")
	c.Assert(response.Change, tc.Not(tc.Equals), "")

	st := o.State()
	st.Lock()
	defer st.Unlock()
	change := st.Change(response.Change)
	c.Assert(change, tc.NotNil)

	c.Check(change.Kind(), tc.Equals, "install-charm")
	tasks := change.Tasks()
	c.Assert(tasks, tc.HasLen, 3)

	c.Check(tasks[0].Kind(), tc.Equals, charmstate.FetchCharmTask)
	c.Check(tasks[1].Kind(), tc.Equals, charmstate.InstallCharmTask)
	c.Check(tasks[1].WaitTasks(), tc.DeepEquals, []*state.Task{tasks[0]})
	c.Check(tasks[2].WaitTasks(), tc.DeepEquals, []*state.Task{tasks[1]})
	for _, task := range tasks[:2] {
		var checksum string
		c.Assert(task.Get("charm-sha256", &checksum), tc.IsNil)

		c.Check(checksum, tc.Equals, "0123456789abcdef0123456789abcdef"+"0123456789abcdef0123456789abcdef")
	}
}

func (s *daemonSuite) TestPostCharmsRejectsInvalidRequest(c *tc.C) {
	o := newOverlord(c)
	defer o.Stop()
	d := New(o)
	for _, body := range []string{
		`{"action":`,
		`{"action":"unknown"}`,
		`{"action":"remove","sha256":"bad"}`,
		`{"action":"remove","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
		`{"action":"install","sha256":"bad"}`,
		`{"action":"stop","sha256":"bad"}`,
		`{"action":"upgrade","sha256":"bad","new-sha256":"bad"}`,
		`{"action":"upgrade","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
		`{"action":"stop","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
	} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/charms", bytes.NewBufferString(body))
		d.Handler().ServeHTTP(recorder, req)
		c.Check(recorder.Code, tc.Equals, http.StatusBadRequest, tc.Commentf("body %s", body))
		var response struct {
			StatusCode int    `json:"status-code"`
			Type       string `json:"type"`
		}
		c.Assert(json.NewDecoder(recorder.Body).Decode(&response), tc.IsNil, tc.Commentf("body %s", body))

		c.Check(response.StatusCode, tc.Equals, http.StatusBadRequest, tc.Commentf("body %s", body))
		c.Check(response.Type, tc.Equals, "error", tc.Commentf("body %s", body))
	}

	st := o.State()
	st.Lock()
	defer st.Unlock()
	c.Check(st.Changes(), tc.HasLen, 0)
	c.Check(st.TaskCount(), tc.Equals, 0)
}

func (s *daemonSuite) TestPostCharmsStopIsDurableAndIdempotent(c *tc.C) {
	s.testPostCharmsTeardown(c, "stop")
}

func (s *daemonSuite) TestPostCharmsRemoveIsDurableAndIdempotent(c *tc.C) {
	s.testPostCharmsTeardown(c, "remove")
}

func (s *daemonSuite) testPostCharmsTeardown(c *tc.C, action string) {
	o := newOverlord(c)
	defer o.Stop()
	st := o.State()
	checksum := strings.Repeat("a", 64)
	st.Lock()
	unpack := st.NewTask("unpack", "Unpacked charm")
	unpack.Set("charm-install-path", "/charm")
	unpack.Set("charm-sha256", checksum)
	unpack.SetStatus(state.DoneStatus)
	install := runtimestate.InstallTask(st, unpack)
	st.NewChange("install", "Installed charm").AddTask(install)
	install.SetStatus(state.DoneStatus)
	st.Unlock()
	d := New(o)
	predecessor := install
	wantChanges := 2
	if action == "remove" {
		recorder := httptest.NewRecorder()
		d.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/charms", strings.NewReader(
			`{"action":"remove","sha256":"`+checksum+`"}`)))
		c.Check(recorder.Code, tc.Equals, http.StatusBadRequest)
		c.Check(strings.Contains(recorder.Body.String(), "must be stopped successfully"), tc.Equals, true)
		st.Lock()
		c.Check(st.Changes(), tc.HasLen, 1)
		st.Unlock()
		stopChange, err := o.RuntimeManager().StopCharm(checksum)
		c.Assert(err, tc.IsNil)
		st.Lock()
		predecessor = stopChange.Tasks()[0]
		predecessor.SetStatus(state.DoneStatus)
		st.Set("charm-lifecycle-"+install.ID(), map[string]any{
			"stop-requested": true, "stop-task": predecessor.ID(), "stopped": true,
		})
		st.Unlock()
		wantChanges = 3
	}
	var first string
	for range 2 {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/charms", strings.NewReader(
			`{"action":"`+action+`","sha256":"`+checksum+`"}`))
		d.Handler().ServeHTTP(recorder, req)
		c.Assert(recorder.Code, tc.Equals, http.StatusAccepted)
		var response struct{ Change string }
		c.Assert(json.NewDecoder(recorder.Body).Decode(&response), tc.IsNil)
		if first == "" {
			first = response.Change
		}
		c.Check(response.Change, tc.Equals, first)
	}
	st.Lock()
	defer st.Unlock()
	c.Check(st.Changes(), tc.HasLen, wantChanges)
	change := st.Change(first)
	c.Assert(change, tc.NotNil)
	c.Check(change.Kind(), tc.Equals, action+"-charm")
	c.Assert(change.Tasks(), tc.HasLen, 1)
	c.Check(change.Tasks()[0].Kind(), tc.Equals, runtimestate.RunHookTask)
	c.Check(change.Tasks()[0].WaitTasks(), tc.DeepEquals, []*state.Task{predecessor})
	if action == "remove" {
		var name string
		c.Assert(change.Tasks()[0].Get("hook-name", &name), tc.IsNil)
		c.Check(name, tc.Equals, "remove")
	}
	stopping, err := runtimestate.Stopping(install)
	c.Assert(err, tc.IsNil)
	c.Check(stopping, tc.Equals, true)
}

func (*daemonSuite) TestPostCharmsUpgradeRequiresStartupAndIsIdempotent(c *tc.C) {
	o := newOverlord(c)
	defer o.Stop()
	st := o.State()
	checksum, target := strings.Repeat("a", 64), strings.Repeat("b", 64)
	st.Lock()
	unpack := st.NewTask("unpack", "Unpacked charm")
	unpack.Set("charm-install-path", "/charm")
	unpack.Set("charm-sha256", checksum)
	unpack.SetStatus(state.DoneStatus)
	install := runtimestate.InstallTask(st, unpack)
	install.Set("charm-install-path", "/charm")
	st.NewChange("install", "Installed charm").AddTask(install)
	install.SetStatus(state.DoneStatus)
	st.Unlock()
	d := New(o)
	post := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		d.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/charms", strings.NewReader(
			`{"action":"upgrade","sha256":"`+checksum+`","new-sha256":"`+target+`"}`)))
		return recorder
	}
	rejected := post()
	c.Check(rejected.Code, tc.Equals, http.StatusBadRequest)
	c.Check(strings.Contains(rejected.Body.String(), "must be started successfully"), tc.Equals, true)
	st.Lock()
	c.Check(st.Changes(), tc.HasLen, 1)
	start := runtimestate.HookTask(st, install, "start")
	st.NewChange("start", "Started charm").AddTask(start)
	start.SetStatus(state.DoneStatus)
	st.Set("charm-lifecycle-"+install.ID(), map[string]any{
		"installed": true, "started": true, "start-task": start.ID(),
	})
	st.Unlock()
	var changeID string
	for range 2 {
		accepted := post()
		c.Assert(accepted.Code, tc.Equals, http.StatusAccepted)
		var response struct{ Change string }
		c.Assert(json.NewDecoder(accepted.Body).Decode(&response), tc.IsNil)
		if changeID == "" {
			changeID = response.Change
		}
		c.Check(response.Change, tc.Equals, changeID)
	}
	st.Lock()
	defer st.Unlock()
	c.Check(st.Changes(), tc.HasLen, 3)
	change := st.Change(changeID)
	c.Check(change.Kind(), tc.Equals, "upgrade-charm")
	c.Assert(change.Tasks(), tc.HasLen, 6)
	c.Check(change.CheckTaskDependencies(), tc.IsNil)
	var sha string
	c.Assert(change.Tasks()[0].Get("charm-sha256", &sha), tc.IsNil)
	c.Check(sha, tc.Equals, target)
	upgrading, err := runtimestate.Upgrading(install)
	c.Assert(err, tc.IsNil)
	c.Check(upgrading, tc.Equals, true)
}

func newOverlord(c *tc.C) *overlord.Overlord {
	charmAPI, err := charmapi.New(config.Endpoint{URL: "https://agent.example.test"})
	c.Assert(err, tc.IsNil)

	configAPI, err := configapi.New(config.Endpoint{URL: "https://config.example.test"})
	c.Assert(err, tc.IsNil)

	o, err := overlord.New(&overlord.Options{
		StatePath:     filepath.Join(c.MkDir(), "state.json"),
		CharmAPI:      charmAPI,
		LeadershipAPI: newLeadershipClient(c), ConfigAPI: configAPI,
	})
	c.Assert(err, tc.IsNil)

	return o
}

func assertReadinessStatus(c *tc.C, d *Daemon, want int) {
	recorder := httptest.NewRecorder()
	d.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ready", nil))

	c.Check(recorder.Code, tc.Equals, want)
	c.Check(recorder.Body.Len(), tc.Equals, 0)
}

// newLeadershipClient supplies a required service without starting network activity.
func newLeadershipClient(c *tc.C) leadershipapi.Client {
	client, err := leadershipapi.New(config.Endpoint{URL: "https://leadership.example.test"})
	c.Assert(err, tc.IsNil)

	return client
}
