package charmstate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/internals/charmapi"
	configstate "github.com/SimonRichardson/charmd/internals/overlord/configapi"
	"github.com/SimonRichardson/charmd/internals/overlord/runtimestate"
	"github.com/SimonRichardson/charmd/internals/overlord/state"
	charmRuntime "github.com/SimonRichardson/charmd/internals/runtime"
)

type upgradeSuite struct{}

var _ = tc.InternalSuite(&upgradeSuite{})

type revisionAPI map[string][]byte

func (a revisionAPI) GetCharmDownloadInfo(_ context.Context, checksum string) (charmapi.DownloadInfo, error) {
	if a[checksum] == nil {
		return charmapi.DownloadInfo{}, errors.New("archive not found")
	}
	return charmapi.DownloadInfo{SHA256: checksum}, nil
}

func (a revisionAPI) DownloadCharm(_ context.Context, info charmapi.DownloadInfo, destination string) error {
	return os.WriteFile(destination, a[info.SHA256], 0644)
}

func (a revisionAPI) add(c *tc.C, files map[string]string) string {
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	var names []string
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		header := &zip.FileHeader{Name: name}
		mode := os.FileMode(0644)
		if strings.HasSuffix(name, "/") {
			mode = os.ModeDir | 0755
		}
		header.SetMode(mode)
		file, err := archive.CreateHeader(header)
		c.Assert(err, tc.IsNil)
		_, err = file.Write([]byte(files[name]))
		c.Assert(err, tc.IsNil)
	}
	c.Assert(archive.Close(), tc.IsNil)
	digest := sha256.Sum256(buffer.Bytes())
	checksum := hex.EncodeToString(digest[:])
	a[checksum] = buffer.Bytes()
	return checksum
}

type upgradeConfig struct {
	value string
	reads []string
}

func (a *upgradeConfig) Get(_ context.Context, selector string) (map[string]any, error) {
	a.reads = append(a.reads, selector)
	return map[string]any{"value": a.value}, nil
}

func (*upgradeConfig) Watch(ctx context.Context, _ func(string)) error {
	<-ctx.Done()
	return ctx.Err()
}

type upgradeRuntime struct {
	calls []charmRuntime.Hook
	run   func(context.Context, charmRuntime.Hook) (charmRuntime.Result, error)
}

func (r *upgradeRuntime) RunHook(ctx context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
	r.calls = append(r.calls, hook)
	if r.run != nil {
		return r.run(ctx, hook)
	}
	return charmRuntime.Result{}, nil
}

type upgradeCheckpoints struct{ snapshots [][]byte }

func (b *upgradeCheckpoints) Checkpoint(data []byte) error {
	b.snapshots = append(b.snapshots, append([]byte(nil), data...))
	return nil
}
func (*upgradeCheckpoints) NeedsCheckpoint() bool      { return true }
func (*upgradeCheckpoints) EnsureBefore(time.Duration) {}

type upgradeFixture struct {
	st         *state.State
	runner     *state.TaskRunner
	manager    *Manager
	runtimeMgr *runtimestate.Manager
	configMgr  *configstate.Manager
	runtime    *upgradeRuntime
	config     *upgradeConfig
	api        revisionAPI
	root       string
	selector   string
	target     string
	install    *state.Task
}

func wireUpgradeFixture(c *tc.C, st *state.State, root string, api revisionAPI) *upgradeFixture {
	f := &upgradeFixture{st: st, root: root, api: api, runtime: &upgradeRuntime{}, config: &upgradeConfig{value: "before"}}
	f.runner = state.NewTaskRunner(st)
	f.runtimeMgr = runtimestate.NewManager(st, f.runner, f.runtime)
	f.manager = NewManager(st, f.runner, api, filepath.Join(root, "charms"))
	f.configMgr = configstate.NewManager(st, f.runner, f.config)
	c.Cleanup(func() { f.runner.Stop(); f.configMgr.Stop(); f.runtimeMgr.Stop() })
	return f
}

func newUpgradeFixture(c *tc.C, backend state.Backend) *upgradeFixture {
	api := make(revisionAPI)
	old := api.add(c, map[string]string{"metadata.yaml": "name: test\n", "old-only": "old", "code": "v1"})
	target := api.add(c, map[string]string{"metadata.yaml": "name: upgraded-test\n", "code": "v2"})
	f := wireUpgradeFixture(c, state.New(backend), c.MkDir(), api)
	f.selector, f.target = old, target
	change, err := f.manager.Install(old)
	c.Assert(err, tc.IsNil)
	f.settle(c)
	f.st.Lock()
	f.install = change.Tasks()[2]
	f.st.Set("config-api-pending-events", map[string]int{old: 1})
	f.st.Unlock()
	f.settle(c)
	c.Assert(f.runtime.calls, tc.HasLen, 3)
	f.config.reads = nil
	f.runtime.calls = nil
	return f
}

func (f *upgradeFixture) settle(c *tc.C) {
	for range 9 {
		c.Assert(f.configMgr.Ensure(), tc.IsNil)
		c.Assert(f.runner.Ensure(), tc.IsNil)
		f.runner.Wait()
	}
}

func (f *upgradeFixture) directory(c *tc.C) string {
	f.st.Lock()
	defer f.st.Unlock()
	var original string
	c.Assert(f.install.Get(charmInstallPathKey, &original), tc.IsNil)
	dir, err := runtimestate.ActiveDirectory(f.install, original)
	c.Assert(err, tc.IsNil)
	return dir
}

func (*upgradeSuite) TestUpgradePreservesDataIdentityAndSubsequentTeardown(c *tc.C) {
	f := newUpgradeFixture(c, nil)
	original := f.directory(c)
	c.Assert(os.WriteFile(filepath.Join(original, "state.db"), []byte("mutable"), 0600), tc.IsNil)
	c.Assert(os.Symlink("state.db", filepath.Join(original, "state-link")), tc.IsNil)
	f.config.value = "upgrade"
	f.runtime.run = func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
		if hook.Name == "upgrade-charm" {
			f.config.value = "follow-up"
		}
		return charmRuntime.Result{}, nil
	}
	change, err := f.manager.Upgrade(f.selector, f.target)
	c.Assert(err, tc.IsNil)
	again, err := f.manager.Upgrade(f.selector, f.target)
	c.Assert(err, tc.IsNil)
	c.Check(again, tc.Equals, change)
	f.settle(c)
	c.Assert(f.runtime.calls, tc.HasLen, 2)
	c.Check(f.runtime.calls[0].Name, tc.Equals, "upgrade-charm")
	c.Check(f.runtime.calls[0].Config, tc.DeepEquals, map[string]any{"value": "upgrade"})
	c.Check(f.runtime.calls[1].Name, tc.Equals, "config-changed")
	for _, hook := range f.runtime.calls {
		c.Check(hook.UnitName, tc.Equals, "test/0")
	}
	c.Check(f.runtime.calls[1].Config, tc.DeepEquals, map[string]any{"value": "follow-up"})
	c.Check(f.config.reads, tc.DeepEquals, []string{f.selector, f.selector})
	dir := f.directory(c)
	c.Check(dir == original, tc.Equals, false)
	c.Check(strings.HasPrefix(dir, filepath.Join(f.root, "instances", f.install.ID())+string(os.PathSeparator)), tc.Equals, true)
	for path, content := range map[string]string{"code": "v2", "state.db": "mutable", "state-link": "mutable"} {
		data, err := os.ReadFile(filepath.Join(dir, path))
		c.Assert(err, tc.IsNil)
		c.Check(string(data), tc.Equals, content)
	}
	_, err = os.Stat(filepath.Join(dir, "old-only"))
	c.Check(os.IsNotExist(err), tc.Equals, true)
	data, err := os.ReadFile(filepath.Join(original, "code"))
	c.Assert(err, tc.IsNil)
	c.Check(string(data), tc.Equals, "v1")
	f.st.Lock()
	c.Check(change.Status(), tc.Equals, state.DoneStatus)
	c.Check(change.CheckTaskDependencies(), tc.IsNil)
	for _, task := range change.Tasks()[1:] {
		var id string
		key := "hook-install-task"
		if task.Kind() == configstate.FetchConfigTask {
			key = "install-task"
		}
		c.Assert(task.Get(key, &id), tc.IsNil)
		c.Check(id, tc.Equals, f.install.ID())
	}
	pending, err := runtimestate.Upgrading(f.install)
	c.Check(err, tc.IsNil)
	c.Check(pending, tc.Equals, false)
	f.st.Unlock()
	// A second upgrade uses the active revision's data and manifest, not v1's.
	c.Assert(os.WriteFile(filepath.Join(dir, "state.db"), []byte("after-v2"), 0600), tc.IsNil)
	third := f.api.add(c, map[string]string{"metadata.yaml": "name: test\n", "v3": "new"})
	_, err = f.manager.Upgrade(f.selector, third)
	c.Assert(err, tc.IsNil)
	f.settle(c)
	thirdDir := f.directory(c)
	data, err = os.ReadFile(filepath.Join(thirdDir, "state.db"))
	c.Assert(err, tc.IsNil)
	c.Check(string(data), tc.Equals, "after-v2")
	_, err = os.Stat(filepath.Join(thirdDir, "code"))
	c.Check(os.IsNotExist(err), tc.Equals, true)
	again, err = f.manager.Upgrade(f.selector, f.target)
	c.Assert(err, tc.IsNil)
	c.Check(again, tc.Equals, change)
	c.Check(f.directory(c), tc.Equals, thirdDir)
	_, err = f.runtimeMgr.StopCharm(f.selector)
	c.Assert(err, tc.IsNil)
	f.settle(c)
	_, err = f.runtimeMgr.RemoveCharm(f.selector)
	c.Assert(err, tc.IsNil)
	f.settle(c)
	c.Assert(f.runtime.calls, tc.HasLen, 6)
	for index, name := range []string{"stop", "remove"} {
		c.Check(f.runtime.calls[4+index].Name, tc.Equals, name)
		c.Check(f.runtime.calls[4+index].CharmDir, tc.Equals, thirdDir)
		c.Check(f.runtime.calls[4+index].UnitName, tc.Equals, "test/0")
	}
}

func (*upgradeSuite) TestRejectsConflictsWithoutCreatingWork(c *tc.C) {
	for _, conflict := range []string{"unstarted", "queued", "failed", "stopping", "same", "invalid", "invalid-target", "running"} {
		f := newUpgradeFixture(c, nil)
		target, selector := f.target, f.selector
		f.st.Lock()
		var current map[string]any
		c.Assert(f.st.Get("charm-lifecycle-"+f.install.ID(), &current), tc.IsNil)
		switch conflict {
		case "unstarted":
			current["started"] = false
		case "stopping":
			current["stop-requested"] = true
		case "same":
			target = selector
		case "invalid":
			selector = "bad"
		case "invalid-target":
			target = "bad"
		default:
			task := runtimestate.HookTask(f.st, f.install, "config-changed")
			f.st.NewChange("config", "Conflicting work").AddTask(task)
			switch conflict {
			case "failed":
				task.SetStatus(state.ErrorStatus)
			case "running":
				task.SetStatus(state.DoingStatus)
			}
		}
		f.st.Set("charm-lifecycle-"+f.install.ID(), current)
		tasks, changes := f.st.TaskCount(), len(f.st.Changes())
		f.st.Unlock()
		_, err := f.manager.Upgrade(selector, target)
		c.Assert(err, tc.NotNil, tc.Commentf("conflict %s", conflict))
		f.st.Lock()
		c.Check(f.st.TaskCount(), tc.Equals, tasks)
		c.Check(f.st.Changes(), tc.HasLen, changes)
		var after map[string]any
		c.Assert(f.st.Get("charm-lifecycle-"+f.install.ID(), &after), tc.IsNil)
		c.Check(after, tc.DeepEquals, current)
		f.st.Unlock()
	}
}

func (*upgradeSuite) TestFailedOrAbortedUpgradeRetainsFenceAndIdentity(c *tc.C) {
	for _, failure := range []string{"download", "upgrade-charm", "config-changed", "abort", "prepare"} {
		f := newUpgradeFixture(c, nil)
		original := f.directory(c)
		f.runtime.run = func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			if hook.Name == failure {
				return charmRuntime.Result{}, errors.New("hook failed")
			}
			return charmRuntime.Result{}, nil
		}
		switch failure {
		case "download":
			delete(f.api, f.target)
		case "prepare":
			c.Assert(os.Remove(filepath.Join(f.root, "charms", f.selector+".charm")), tc.IsNil)
		}
		change, err := f.manager.Upgrade(f.selector, f.target)
		c.Assert(err, tc.IsNil)
		if failure == "abort" {
			f.st.Lock()
			change.Abort()
			f.st.Unlock()
		}
		f.settle(c)
		c.Check(f.directory(c) == original, tc.Equals, failure == "download" || failure == "abort" || failure == "prepare")
		_, err = f.runtimeMgr.StopCharm(f.selector)
		c.Check(err, tc.ErrorMatches, ".*outstanding upgrade")
		_, err = f.manager.Install(f.selector)
		c.Check(err, tc.ErrorMatches, ".*outstanding upgrade")
		_, err = f.manager.Upgrade(f.selector, strings.Repeat("f", 64))
		c.Check(err, tc.ErrorMatches, ".*outstanding upgrade")
		f.st.Lock()
		f.st.Set("config-api-pending-events", map[string]int{f.selector: 2})
		data, err := f.st.MarshalJSON()
		c.Assert(err, tc.IsNil)
		f.st.Unlock()
		st, err := state.ReadState(nil, bytes.NewReader(data))
		c.Assert(err, tc.IsNil)
		restored := wireUpgradeFixture(c, st, f.root, f.api)
		again, err := restored.manager.Upgrade(f.selector, f.target)
		c.Assert(err, tc.IsNil)
		c.Check(again.ID(), tc.Equals, change.ID())
		restored.settle(c)
		c.Check(restored.runtime.calls, tc.HasLen, 0)
		st.Lock()
		var events map[string]int
		c.Assert(st.Get("config-api-pending-events", &events), tc.IsNil)
		c.Check(events[f.selector], tc.Equals, 2)
		st.Unlock()
	}
}

func (*upgradeSuite) TestEveryUpgradeCheckpointRecovers(c *tc.C) {
	backend := &upgradeCheckpoints{}
	f := newUpgradeFixture(c, backend)
	backend.snapshots = nil
	change, err := f.manager.Upgrade(f.selector, f.target)
	c.Assert(err, tc.IsNil)
	f.settle(c)
	seen := map[string]map[string]bool{"upgrade-charm": {}, "config-changed": {}}
	for _, snapshot := range backend.snapshots {
		st, err := state.ReadState(nil, bytes.NewReader(snapshot))
		c.Assert(err, tc.IsNil)
		restored := wireUpgradeFixture(c, st, f.root, f.api)
		var steps [2]string
		restored.runtime.run = func(_ context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			c.Check(hook.UnitName, tc.Equals, "test/0")
			return charmRuntime.Result{}, nil
		}
		var statuses [2]state.Status
		st.Lock()
		tasks := st.Change(change.ID()).Tasks()
		for index, task := range []*state.Task{tasks[3], tasks[5]} {
			var progress struct{ Step string }
			c.Assert(task.Get("hook-state", &progress), tc.IsNil)
			steps[index], statuses[index] = progress.Step, task.Status()
			name := []string{"upgrade-charm", "config-changed"}[index]
			seen[name][progress.Step] = true
		}
		st.Unlock()
		reads := 0
		restored.runtimeMgr.Leadership = func(context.Context, *state.Task) (bool, error) { reads++; return false, nil }
		restored.settle(c)
		wantCalls := 0
		uncertain := false
		for index, step := range steps {
			if step == "pending" {
				uncertain = true
			}
			if !uncertain && step == "queued" && statuses[index] != state.DoneStatus {
				wantCalls++
			}
		}
		c.Check(restored.runtime.calls, tc.HasLen, wantCalls, tc.Commentf("steps %v", steps))
		c.Check(reads, tc.Equals, wantCalls)
		st.Lock()
		pending, err := runtimestate.Upgrading(st.Task(f.install.ID()))
		c.Assert(err, tc.IsNil)
		c.Check(pending, tc.Equals, uncertain)
		if uncertain {
			c.Check(st.Change(change.ID()).Status(), tc.Equals, state.ErrorStatus)
		} else {
			c.Check(st.Change(change.ID()).Status(), tc.Equals, state.DoneStatus)
		}
		st.Unlock()
	}
	for name, steps := range seen {
		c.Check(steps, tc.DeepEquals, map[string]bool{"queued": true, "pending": true, "done": true, "committed": true}, tc.Commentf("hook %s", name))
	}
}

func (*upgradeSuite) TestPublicationBeforeCheckpointIsReconciledWithoutRecopy(c *tc.C) {
	f := newUpgradeFixture(c, nil)
	change, err := f.manager.Upgrade(f.selector, f.target)
	c.Assert(err, tc.IsNil)
	c.Assert(f.runner.Ensure(), tc.IsNil) // Download only.
	f.runner.Wait()
	f.st.Lock()
	data, err := f.st.MarshalJSON()
	c.Assert(err, tc.IsNil)
	deploymentID := change.Tasks()[1].ID()
	f.st.Unlock()
	destination := filepath.Join(f.root, "instances", f.install.ID(), "revisions", deploymentID, "charm")
	c.Assert(prepareRevision(context.Background(), f.directory(c),
		filepath.Join(f.root, "charms", f.selector+".charm"),
		filepath.Join(f.root, "charms", f.target+".charm"), destination), tc.IsNil)
	c.Assert(os.WriteFile(filepath.Join(destination, "published-data"), []byte("keep"), 0600), tc.IsNil)
	st, err := state.ReadState(nil, bytes.NewReader(data))
	c.Assert(err, tc.IsNil)
	restored := wireUpgradeFixture(c, st, f.root, f.api)
	restored.settle(c)
	contents, err := os.ReadFile(filepath.Join(destination, "published-data"))
	c.Assert(err, tc.IsNil)
	c.Check(string(contents), tc.Equals, "keep")
	c.Assert(restored.runtime.calls, tc.HasLen, 2)
	c.Check(restored.runtime.calls[0].CharmDir, tc.Equals, destination)
}

func (*upgradeSuite) TestRecognizedCancellationRequeuesEachUpgradeHook(c *tc.C) {
	for _, name := range []string{"upgrade-charm", "config-changed"} {
		f := newUpgradeFixture(c, nil)
		entered := make(chan struct{})
		f.runtime.run = func(ctx context.Context, hook charmRuntime.Hook) (charmRuntime.Result, error) {
			if hook.Name == name {
				close(entered)
				<-ctx.Done()
				return charmRuntime.Result{}, ctx.Err()
			}
			return charmRuntime.Result{}, nil
		}
		change, err := f.manager.Upgrade(f.selector, f.target)
		c.Assert(err, tc.IsNil)
		// Stop driving before the selected blocking handler, then cancel the runner.
		steps := 4
		if name == "config-changed" {
			steps = 6
		}
		for range steps - 1 {
			c.Assert(f.runner.Ensure(), tc.IsNil)
			f.runner.Wait()
		}
		c.Assert(f.runner.Ensure(), tc.IsNil)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			c.Fatal("upgrade hook did not enter")
		}
		f.runner.Stop()
		f.st.Lock()
		data, err := f.st.MarshalJSON()
		c.Assert(err, tc.IsNil)
		f.st.Unlock()
		st, err := state.ReadState(nil, bytes.NewReader(data))
		c.Assert(err, tc.IsNil)
		restored := wireUpgradeFixture(c, st, f.root, f.api)
		restored.settle(c)
		want := 2
		if name == "config-changed" {
			want = 1
		}
		c.Assert(restored.runtime.calls, tc.HasLen, want)
		c.Check(restored.runtime.calls[0].Name, tc.Equals, name)
		st.Lock()
		c.Check(st.Change(change.ID()).Status(), tc.Equals, state.DoneStatus)
		st.Unlock()
	}
}

func (*upgradeSuite) TestPreparationPreservesUntrackedDataAndDoesNotFollowSymlinks(c *tc.C) {
	f := newUpgradeFixture(c, nil)
	source := f.directory(c)
	c.Assert(os.MkdirAll(filepath.Join(source, "untracked"), 0755), tc.IsNil)
	c.Assert(os.WriteFile(filepath.Join(source, "untracked", "data"), []byte("keep"), 0600), tc.IsNil)
	c.Assert(os.Symlink("/does-not-exist", filepath.Join(source, "broken-link")), tc.IsNil)
	c.Assert(os.MkdirAll(filepath.Join(source, "empty-obsolete"), 0755), tc.IsNil)
	c.Assert(os.WriteFile(filepath.Join(source, "new-package-file"), []byte("replaced"), 0600), tc.IsNil)
	f.target = f.api.add(c, map[string]string{"metadata.yaml": "name: test\n", "new-package-file": "package"})
	change, err := f.manager.Upgrade(f.selector, f.target)
	c.Assert(err, tc.IsNil)
	f.settle(c)
	f.st.Lock()
	changeErr, status := change.Err(), change.Status()
	f.st.Unlock()
	c.Assert(changeErr, tc.IsNil)
	c.Assert(status, tc.Equals, state.DoneStatus)
	dir := f.directory(c)
	for path, want := range map[string]string{"untracked/data": "keep", "new-package-file": "package"} {
		contents, err := os.ReadFile(filepath.Join(dir, path))
		c.Assert(err, tc.IsNil)
		c.Check(string(contents), tc.Equals, want)
	}
	link, err := os.Readlink(filepath.Join(dir, "broken-link"))
	c.Assert(err, tc.IsNil)
	c.Check(link, tc.Equals, "/does-not-exist")
	_, err = os.Stat(filepath.Join(dir, "empty-obsolete"))
	c.Check(os.IsNotExist(err), tc.Equals, true)
}

func (*upgradeSuite) TestUpgradeRetainsDirectoryPermissionsUnlessExplicitlyReplaced(c *tc.C) {
	f := newUpgradeFixture(c, nil)
	source := f.directory(c)
	for _, name := range []string{"private", "replaced"} {
		c.Assert(os.Mkdir(filepath.Join(source, name), 0700), tc.IsNil)
		c.Assert(os.WriteFile(filepath.Join(source, name, "data"), []byte("keep"), 0600), tc.IsNil)
	}
	// The package creates private/ implicitly, but explicitly supplies replaced/.
	f.target = f.api.add(c, map[string]string{
		"metadata.yaml": "name: test\n", "private/new-file": "package", "replaced/": "",
	})
	change, err := f.manager.Upgrade(f.selector, f.target)
	c.Assert(err, tc.IsNil)
	f.settle(c)
	f.st.Lock()
	changeErr, status := change.Err(), change.Status()
	f.st.Unlock()
	c.Assert(changeErr, tc.IsNil)
	c.Assert(status, tc.Equals, state.DoneStatus)
	dir := f.directory(c)
	info, err := os.Stat(filepath.Join(dir, "private"))
	c.Assert(err, tc.IsNil)
	c.Check(info.Mode().Perm(), tc.Equals, os.FileMode(0700))
	info, err = os.Stat(filepath.Join(dir, "replaced"))
	c.Assert(err, tc.IsNil)
	c.Check(info.Mode().Perm(), tc.Equals, os.FileMode(0755))
}
