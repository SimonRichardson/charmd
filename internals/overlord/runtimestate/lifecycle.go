package runtimestate

import (
	"errors"
	"fmt"
	"time"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// lifecycle records startup and periodic hook progress independently of transient
// config notifications and task-runner status. Each installation owns its lifecycle.
type lifecycle struct {
	Installed        bool      `json:"installed"`
	Started          bool      `json:"started"`
	StartTask        string    `json:"start-task,omitempty"`
	NextUpdateStatus time.Time `json:"next-update-status,omitempty"`
	UpdateStatusTask string    `json:"update-status-task,omitempty"`
}

// installationID follows older dependency chains when an explicit identity is absent.
// The caller holds state; a hook may depend on a config fetch or another hook.
func installationID(task *state.Task) (string, error) {
	seen := make(map[string]bool)
	for task != nil && !seen[task.ID()] {
		seen[task.ID()] = true
		var id, name string
		if task.Get("hook-install-task", &id) == nil && id != "" {
			return id, nil
		}
		if task.Kind() == RunHookTask && task.Get("hook-name", &name) == nil && name == "install" {
			return task.ID(), nil
		}
		previous := task.WaitTasks()
		if len(previous) != 1 {
			break
		}
		task = previous[0]
	}
	return "", fmt.Errorf("hook has no installation identity")
}

// readLifecycle loads the installation's durable startup state under the state lock.
func (m *Manager) readLifecycle(id string) (lifecycle, error) {
	var current lifecycle
	err := m.state.Get("charm-lifecycle-"+id, &current)
	if errors.Is(err, state.ErrNoState) {
		err = nil
	}
	return current, err
}

// commitLifecycle schedules start with the first successful config commit, then
// arms periodic updates on successful startup/update commit. The caller holds
// state, and commitHook does not repeat already committed lifecycle effects.
func (m *Manager) commitLifecycle(task *state.Task, name string) error {
	if name != "install" && name != "config-changed" && name != "start" && name != "update-status" {
		return nil
	}
	id, err := installationID(task)
	if err != nil {
		return err
	}
	current, err := m.readLifecycle(id)
	if err != nil {
		return err
	}
	switch name {
	case "install":
		current.Installed = true
	case "config-changed":
		install := m.state.Task(id)
		if install == nil || install.Status() != state.DoneStatus {
			return fmt.Errorf("configuration cannot start an incomplete installation")
		}
		current.Installed = true
		if !current.Started && current.StartTask == "" {
			start := HookTask(m.state, task, "start")
			start.Set("hook-install-task", id)
			task.Change().AddTask(start)
			current.StartTask = start.ID()
			m.state.EnsureBefore(0)
		}
	case "start":
		if !current.Installed || current.StartTask != task.ID() {
			return fmt.Errorf("start hook does not belong to the pending startup")
		}
		if !current.Started {
			current.Started = true
			current.NextUpdateStatus = m.now().Add(updateStatusInterval)
			m.state.EnsureBefore(updateStatusInterval)
		}
	case "update-status":
		// Retain the task identity until the runner also finishes bookkeeping,
		// so an overdue deadline cannot overlap commit-only recovery.
		if current.UpdateStatusTask == task.ID() {
			current.NextUpdateStatus = m.now().Add(updateStatusInterval)
			m.state.EnsureBefore(updateStatusInterval)
		}
	}
	task.Set("hook-install-task", id)
	m.state.Set("charm-lifecycle-"+id, current)
	return nil
}

// startPending gives the initial start priority over subsequent config hooks.
// Failed/interrupted starts retain this gate until resolved. The caller holds state.
func (m *Manager) startPending(task *state.Task) bool {
	var name string
	if task.Get("hook-name", &name) != nil || name != "config-changed" {
		return false
	}
	id, err := installationID(task)
	if err != nil {
		return false
	}
	current, err := m.readLifecycle(id)
	if err != nil || current.Started || current.StartTask == "" {
		return false
	}
	return true
}
