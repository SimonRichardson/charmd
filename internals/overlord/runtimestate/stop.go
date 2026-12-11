package runtimestate

import (
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// Stopping reports terminal stop intent for a task's installation. Caller holds state.
// Service managers use this boundary rather than reading runtime lifecycle records.
func Stopping(task *state.Task) (bool, error) {
	id, err := installationID(task)
	if err != nil {
		return false, err
	}
	var current lifecycle
	err = task.State().Get("charm-lifecycle-"+id, &current)
	if errors.Is(err, state.ErrNoState) {
		return false, nil
	}
	return current.StopRequested, err
}

// StopCharm atomically records stop intent and bounded work for the latest successful
// installation. Repeated requests return the original change, not a hook retry.
func (m *Manager) StopCharm(checksum string) (*state.Change, error) {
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
	if current.StopRequested {
		task := m.state.Task(current.StopTask)
		if task == nil || task.Change() == nil {
			return nil, fmt.Errorf("stop task %q is missing its change", current.StopTask)
		}
		return task.Change(), nil
	}
	if pending, err := Upgrading(install); err != nil {
		return nil, err
	} else if pending {
		return nil, fmt.Errorf("charm %q has an outstanding upgrade", checksum)
	}
	change := m.state.NewChange("stop-charm", fmt.Sprintf("Stop charm %q", checksum))
	hook := HookTask(m.state, install, "stop")
	change.AddTask(hook)
	current.StopRequested = true
	current.StopTask = hook.ID()
	m.state.Set("charm-lifecycle-"+install.ID(), current)
	m.state.EnsureBefore(0)
	return change, nil
}

func validateCharmChecksum(checksum string) error {
	if len(checksum) != 64 {
		return fmt.Errorf("invalid charm checksum %q", checksum)
	}
	if _, err := hex.DecodeString(checksum); err != nil {
		return fmt.Errorf("invalid charm checksum %q", checksum)
	}
	return nil
}

// prepareLifecycleHook fences queued work and chooses teardown execution snapshots.
// It is checked again after external preparation, under the execution checkpoint lock.
func (m *Manager) prepareLifecycleHook(task *state.Task, input invocation) (invocation, error) {
	id, err := installationID(task)
	if err != nil {
		return input, err
	}
	current, err := m.readLifecycle(id)
	if err != nil {
		return input, err
	}
	input.Dir, err = ActiveDirectory(task, input.Dir)
	if err != nil {
		return input, err
	}
	input.UnitName = current.UnitName
	if input.Name == "stop" {
		if !current.StopRequested || current.StopTask != task.ID() {
			return input, fmt.Errorf("stop hook does not belong to the requested teardown")
		}
		if current.Stopped || !current.Started {
			return input, ErrSkipHook
		}
		return m.latestConfig(id, input)
	}
	if input.Name == "remove" {
		if !current.RemoveRequested || current.RemoveTask != task.ID() || !current.Stopped {
			return input, fmt.Errorf("remove hook does not belong to the requested teardown")
		}
		previous := task.WaitTasks()
		if len(previous) != 1 || previous[0].ID() != current.StopTask || previous[0].Status() != state.DoneStatus {
			return input, fmt.Errorf("remove hook requires its successful stop task")
		}
		if current.Removed {
			return input, ErrSkipHook
		}
		return m.latestConfig(id, input)
	}
	if current.StopRequested {
		return input, ErrSkipHook
	}
	return input, nil
}

// stopWaiting orders commit-only recovery before teardown, independently of task
// map iteration order. A recovered start/config success must inform stop's inputs.
// Caller holds state; the runner has already excluded live concurrent hooks.
func (m *Manager) stopWaiting(task *state.Task) bool {
	var name string
	if task.Get("hook-name", &name) != nil || name != "stop" {
		return false
	}
	id, err := installationID(task)
	if err != nil {
		return false
	}
	for _, other := range m.state.Tasks() {
		if other.ID() == task.ID() || other.Kind() != RunHookTask || other.Status().Ready() || !HookExecuted(other) {
			continue
		}
		otherID, err := installationID(other)
		if err == nil && otherID == id {
			return true
		}
	}
	return false
}

// latestConfig selects only genuinely successful config hooks, not quiesced work.
// Caller holds state; the chosen snapshot is immutable during execution.
func (m *Manager) latestConfig(id string, input invocation) (invocation, error) {
	var latest *state.Task
	for _, candidate := range m.state.Tasks() {
		var name string
		if candidate.Kind() != RunHookTask || candidate.Status() != state.DoneStatus ||
			candidate.Get("hook-name", &name) != nil || name != "config-changed" {
			continue
		}
		candidateID, err := installationID(candidate)
		if err != nil || candidateID != id {
			continue
		}
		progress, err := readHookState(candidate)
		if err != nil {
			return input, err
		}
		if !progress.Skipped &&
			(latest == nil || candidate.ReadyTime().After(latest.ReadyTime())) {
			latest = candidate
		}
	}
	if latest != nil {
		if err := latest.Get("hook-config", &input.Config); err != nil {
			return input, err
		}
	}
	return input, nil
}
