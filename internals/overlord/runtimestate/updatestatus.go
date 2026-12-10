package runtimestate

import (
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// updateStatusInterval matches Juju's default model interval.
const updateStatusInterval = 5 * time.Minute

// statusTimer mirrors Juju's transient remote/local update-status versions.
// Access is serialized by the shared state lock, but these values are not persisted.
type statusTimer struct {
	next     time.Time
	version  uint64
	consumed uint64
}

// jitterUpdateStatus samples the same uniform ±20% interval as Juju's timer.
// See the pinned timer.go reference in DESIGN.md; this is independently written.
func jitterUpdateStatus(interval time.Duration) time.Duration {
	spread := interval / 5
	if spread == 0 {
		return interval
	}
	return interval - spread + time.Duration(rand.Int64N(int64(2*spread)))
}

// SetUpdateStatusInterval applies an interval notification and resets each timer
// without emitting a tick. A future Juju adapter can supply watched model settings.
func (m *Manager) SetUpdateStatusInterval(interval time.Duration) error {
	if interval < time.Minute || interval > time.Hour {
		return fmt.Errorf("update-status interval must be between 1m and 60m")
	}
	m.state.Lock()
	defer m.state.Unlock()
	if m.stopped {
		return fmt.Errorf("runtime manager is stopped")
	}
	m.interval = interval
	for _, timer := range m.timers {
		delay := m.jitter(interval)
		timer.next = m.now().Add(delay)
		m.scheduleStatus(delay)
	}
	return nil
}

// Stop removes the manager's observer; the overlord owns the only scheduling loop.
func (m *Manager) Stop() {
	m.state.Lock()
	defer m.state.Unlock()
	if !m.stopped {
		m.stopped = true
		m.state.RemoveTaskStatusChangedHandler(m.observerID)
	}
}

// timerFor initializes a fresh timer on first observation, including after restart.
// Caller holds the state lock.
func (m *Manager) timerFor(id string) *statusTimer {
	timer := m.timers[id]
	if timer == nil {
		delay := m.jitter(m.interval)
		timer = &statusTimer{next: m.now().Add(delay)}
		m.timers[id] = timer
		m.scheduleStatus(delay)
	}
	return timer
}

// observeStatus captures the timer version for an operation before external I/O.
// The snapshot is intentionally transient: Juju's remote versions reset at restart.
func (m *Manager) observeStatus(task *state.Task) {
	if id, err := installationID(task); err == nil {
		m.observed[task.ID()] = m.timerFor(id).version
	}
}

// commitStatus consumes only the selected snapshot, not ticks received in-flight.
// Every successful hook consumes a version, not just update-status hooks.
func (m *Manager) commitStatus(task *state.Task) {
	if version, ok := m.observed[task.ID()]; ok {
		if id, err := installationID(task); err == nil {
			timer := m.timerFor(id)
			timer.consumed = max(timer.consumed, version)
		}
		delete(m.observed, task.ID())
	}
}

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

// Ensure observes timer ticks independently of hook execution, then queues idle
// work. Each delayed expiry produces one version, never a catch-up burst.
func (m *Manager) Ensure() error {
	m.state.Lock()
	defer m.state.Unlock()
	if m.stopped {
		return nil
	}
	now := m.now()
	installs := m.latestInstalls()
	for _, install := range installs {
		m.timerFor(install.ID())
	}
	// Start observing a new local unit while its archive/install work is still
	// pending, just as Juju starts its remote watcher before lifecycle hooks.
	for _, task := range m.state.Tasks() {
		var name string
		if task.Kind() == RunHookTask && !task.Status().Ready() &&
			task.Get("hook-name", &name) == nil && name == "install" {
			m.timerFor(task.ID())
		}
	}
	for _, timer := range m.timers {
		if !now.Before(timer.next) {
			timer.version++
			timer.next = now.Add(m.jitter(m.interval))
		}
		m.scheduleStatus(timer.next.Sub(now))
	}
	for checksum, install := range installs {
		timer := m.timerFor(install.ID())
		current, err := m.readLifecycle(install.ID())
		if err != nil {
			return err
		}
		if !current.Started {
			continue
		}
		if timer.version == timer.consumed {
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
	progress, err := readHookState(task)
	if err != nil {
		return input, err
	}
	// A recognized cancellation retains a real queued hook operation across
	// restart. Unprepared periodic work is only a transient idle opportunity.
	timer := m.timerFor(id)
	if progress.Invocation.Name == "" && timer.version == timer.consumed {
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

// statusWaiting gives ordinary work priority over an unprepared idle update.
// A previously executed/canceled hook retains Juju's queued-operation priority.
// Caller holds state.
func (m *Manager) statusWaiting(task *state.Task) bool {
	var name, checksum string
	if task.Get("hook-name", &name) != nil || name != "update-status" {
		return false
	}
	progress, err := readHookState(task)
	if err != nil || progress.Invocation.Name != "" {
		return false
	}
	if task.Get("charm-sha256", &checksum) != nil {
		return false
	}
	for _, other := range m.state.Tasks() {
		var sha, hook string
		if other.ID() == task.ID() || other.Status().Ready() ||
			other.Get("charm-sha256", &sha) != nil || sha != checksum {
			continue
		}
		if other.Get("hook-name", &hook) == nil && hook == "update-status" {
			continue
		}
		return true
	}
	return false
}
