package runtimestate

import (
	"fmt"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// RemoveCharm atomically records terminal removal intent after an explicit,
// successful stop. Repeated requests return the original change, not a retry.
func (m *Manager) RemoveCharm(checksum string) (*state.Change, error) {
	if err := validateCharmChecksum(checksum); err != nil {
		return nil, err
	}
	m.state.Lock()
	defer m.state.Unlock()
	if m.stopped {
		return nil, fmt.Errorf("runtime manager is stopped")
	}
	install := m.latestInstalls()[checksum]
	if install == nil {
		return nil, fmt.Errorf("charm %q has no successful installation", checksum)
	}
	current, err := m.readLifecycle(install.ID())
	if err != nil {
		return nil, err
	}
	if current.RemoveRequested {
		task := m.state.Task(current.RemoveTask)
		if task == nil || task.Change() == nil {
			return nil, fmt.Errorf("remove task %q is missing its change", current.RemoveTask)
		}
		return task.Change(), nil
	}
	if !current.StopRequested || !current.Stopped {
		return nil, fmt.Errorf("charm %q must be stopped successfully before removal", checksum)
	}
	stop := m.state.Task(current.StopTask)
	if stop == nil || stop.Change() == nil {
		return nil, fmt.Errorf("stop task %q is missing its change", current.StopTask)
	}
	if stop.Status() != state.DoneStatus {
		return nil, fmt.Errorf("charm %q must be stopped successfully before removal", checksum)
	}
	change := m.state.NewChange("remove-charm", fmt.Sprintf("Remove charm %q", checksum))
	hook := HookTask(m.state, stop, "remove")
	change.AddTask(hook)
	current.RemoveRequested = true
	current.RemoveTask = hook.ID()
	m.state.Set("charm-lifecycle-"+install.ID(), current)
	m.state.EnsureBefore(0)
	return change, nil
}
