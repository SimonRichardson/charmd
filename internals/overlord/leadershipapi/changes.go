package leadershipapi

import (
	"fmt"
	"github.com/SimonRichardson/charmd/internals/overlord/runtimestate"
	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// completed commits leadership acceptance only after a successful election hook.
// State holds its lock while invoking observers.
func (m *Manager) completed(task *state.Task, _, status state.Status) {
	if status != state.DoneStatus || task.Kind() != runtimestate.RunHookTask {
		return
	}
	var name, checksum string
	if task.Get("hook-name", &name) != nil {
		return
	}
	if name == "leader-elected" && task.Get("charm-sha256", &checksum) == nil {
		var leader bool
		var epoch int
		_ = task.Get("leadership-epoch", &epoch) // Legacy tasks default to epoch zero.
		if task.Get("hook-leader", &leader) == nil && epoch == m.epoch(checksum) {
			m.state.Set("leadership-accepted-"+checksum, leader)
		}
	}
	m.state.EnsureBefore(0)
}

// blocked prioritizes outstanding leadership work, while never blocking installation.
// Failed election changes deliberately block ordinary hooks until resolved.
func (m *Manager) blocked(task *state.Task, _ []*state.Task) bool {
	if task.Kind() != runtimestate.RunHookTask || runtimestate.HookExecuted(task) || runtimestate.InUpgrade(task) {
		return false
	}
	var name, checksum string
	_ = task.Get("hook-name", &name) // Invalid metadata is diagnosed by the hook handler.
	_ = task.Get("charm-sha256", &checksum)
	if stopping, err := runtimestate.Stopping(task); err == nil && stopping && name != "stop" && name != "remove" {
		return false // Let queued ordinary/election work reach its skip journal.
	}
	if name == "install" || name == "leader-elected" || checksum == "" {
		return false
	}
	var leader bool
	_ = m.state.Get("leadership-current-"+checksum, &leader) // Unknown authority defaults to false.
	return leader && m.pending(checksum) != nil
}

// pending finds election work that has not completed successfully. The caller holds state.
func (m *Manager) pending(checksum string) *state.Task {
	for _, task := range m.state.Tasks() {
		var name, sha string
		if task.Kind() == runtimestate.RunHookTask && task.Get("hook-name", &name) == nil && name == "leader-elected" && task.Get("charm-sha256", &sha) == nil && sha == checksum && task.Status() != state.DoneStatus {
			var epoch int
			_ = task.Get("leadership-epoch", &epoch) // Legacy tasks default to epoch zero.
			if epoch == m.epoch(checksum) {
				return task
			}
		}
	}
	return nil
}

// Ensure schedules elections for known installed charms; pre-install events remain in state.
func (m *Manager) Ensure() error {
	if err := m.refresh(); err != nil {
		return err
	}
	m.state.Lock()
	defer m.state.Unlock()
	installs := make(map[string]*state.Task)
	for _, task := range m.state.Tasks() {
		var name, checksum string
		if task.Kind() != runtimestate.RunHookTask || task.Status() != state.DoneStatus || task.Get("hook-name", &name) != nil || name != "install" || task.Get("charm-sha256", &checksum) != nil {
			continue
		}
		if old := installs[checksum]; old == nil || task.SpawnTime().After(old.SpawnTime()) {
			installs[checksum] = task
		}
	}
	for checksum, install := range installs {
		if err := m.reconcile(checksum, install); err != nil {
			return err
		}
	}
	return nil
}

// reconcile creates at most one outstanding election. The caller holds state.
func (m *Manager) reconcile(checksum string, install *state.Task) error {
	stopping, err := runtimestate.Stopping(install)
	if err != nil {
		return err
	}
	if stopping {
		return nil
	}
	if upgrading, err := runtimestate.Upgrading(install); err != nil {
		return err
	} else if upgrading {
		return nil
	}
	var leader, accepted bool
	// Unknown authority and acceptance default to false.
	_ = m.state.Get("leadership-current-"+checksum, &leader)
	_ = m.state.Get("leadership-accepted-"+checksum, &accepted)
	if !leader {
		m.state.Set("leadership-accepted-"+checksum, false)
		return nil
	}
	if accepted || m.pending(checksum) != nil {
		return nil
	}
	change := m.state.NewChange("change-leadership", fmt.Sprintf("Accept leadership for charm %q", checksum))
	hook := runtimestate.HookTask(m.state, m.predecessor(checksum, install), "leader-elected")
	hook.Set("leadership-epoch", m.epoch(checksum))
	change.AddTask(hook)
	m.state.EnsureBefore(0)
	return nil
}

// predecessor carries the latest successful configuration into election hooks.
// A currently running ordinary hook takes precedence and must finish first, so
// its result becomes the election's immutable input. The caller holds state.
func (m *Manager) predecessor(checksum string, install *state.Task) *state.Task {
	previous := install
	for _, task := range m.state.Tasks() {
		var sha, name string
		if task.Kind() != runtimestate.RunHookTask || task.Get("charm-sha256", &sha) != nil || sha != checksum || task.Get("hook-name", &name) != nil || name != "config-changed" {
			continue
		}
		if task.Status() == state.DoingStatus && runtimestate.HookStarted(task) {
			return task
		}
		if task.Status() == state.DoneStatus && task.ReadyTime().After(previous.ReadyTime()) {
			previous = task
		}
	}
	return previous
}
