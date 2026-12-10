package runtimestate

import (
	"fmt"
	"time"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// updateStatusInterval is local adapter policy, not a controller/model setting.
const updateStatusInterval = 5 * time.Minute

// latestInstalls resolves the prototype's checksum identity under the state lock.
func (m *Manager) latestInstalls() map[string]*state.Task {
	installs := make(map[string]*state.Task)
	for _, task := range m.state.Tasks() {
		var name, checksum string
		if task.Kind() != RunHookTask || task.Status() != state.DoneStatus ||
			task.Get("hook-name", &name) != nil || name != "install" ||
			task.Get("charm-sha256", &checksum) != nil || checksum == "" {
			continue
		}
		if old := installs[checksum]; old == nil || task.SpawnTime().After(old.SpawnTime()) {
			installs[checksum] = task
		}
	}
	return installs
}

// Ensure reconciles durable periodic deadlines; the shared runner executes hooks.
func (m *Manager) Ensure() error {
	m.state.Lock()
	defer m.state.Unlock()
	now := m.now()
	for checksum, install := range m.latestInstalls() {
		current, err := m.readLifecycle(install.ID())
		if err != nil {
			return err
		}
		if !current.Started {
			continue
		}
		if current.UpdateStatusTask != "" {
			pending := m.state.Task(current.UpdateStatusTask)
			if pending == nil {
				return fmt.Errorf("update-status task %q is missing", current.UpdateStatusTask)
			}
			if pending.Status() != state.DoneStatus {
				continue
			}
		}
		start := m.state.Task(current.StartTask)
		if start == nil || start.Status() != state.DoneStatus {
			continue
		}
		if current.NextUpdateStatus.IsZero() {
			// Older checkpoints have startup state but no periodic deadline.
			current.NextUpdateStatus = now.Add(updateStatusInterval)
			m.state.Set("charm-lifecycle-"+install.ID(), current)
		}
		if delay := current.NextUpdateStatus.Sub(now); delay > 0 {
			m.state.EnsureBefore(delay)
			continue
		}
		change := m.state.NewChange("update-status", fmt.Sprintf("Update status for charm %q", checksum))
		hook := HookTask(m.state, start, "update-status")
		change.AddTask(hook)
		current.UpdateStatusTask = hook.ID()
		m.state.Set("charm-lifecycle-"+install.ID(), current)
		m.state.EnsureBefore(0)
	}
	return nil
}

// prepareUpdateStatus fences superseded installations and selects the latest
// successful config snapshot at execution, not at enqueue time. Caller holds state.
func (m *Manager) prepareUpdateStatus(task *state.Task, input invocation) (invocation, error) {
	id, err := installationID(task)
	if err != nil {
		return input, err
	}
	var checksum string
	if err := task.Get("charm-sha256", &checksum); err != nil {
		return input, err
	}
	install := m.latestInstalls()[checksum]
	if install == nil || install.ID() != id {
		return input, ErrSkipHook
	}
	var latest *state.Task
	for _, candidate := range m.state.Tasks() {
		var name string
		if candidate.Kind() != RunHookTask || candidate.Status() != state.DoneStatus ||
			candidate.Get("hook-name", &name) != nil || name != "config-changed" {
			continue
		}
		candidateID, err := installationID(candidate)
		if err == nil && candidateID == id && (latest == nil || candidate.ReadyTime().After(latest.ReadyTime())) {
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
