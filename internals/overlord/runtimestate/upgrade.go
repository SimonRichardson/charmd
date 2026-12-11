package runtimestate

import (
	"errors"
	"fmt"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// PrepareUpgradeTask publishes and activates a private local-adapter revision.
// The charm manager owns its filesystem handler; the runtime owns serialization.
const PrepareUpgradeTask = "prepare-charm-upgrade"

// UpgradePlan is validated and recorded while the caller holds shared state.
// Existing is non-nil for an idempotent request, including a failed transition.
type UpgradePlan struct {
	Install  *state.Task
	Existing *state.Change
	current  lifecycle
	target   string
}

// PlanUpgrade validates an idle, started local installation without mutating state.
// The selector remains the original checksum across upgrades, not the active artifact.
func PlanUpgrade(st *state.State, checksum, target string) (*UpgradePlan, error) {
	if err := validateCharmChecksum(checksum); err != nil {
		return nil, err
	}
	if err := validateCharmChecksum(target); err != nil {
		return nil, err
	}
	install := latestInstalls(st)[checksum]
	if install == nil {
		return nil, fmt.Errorf("charm %q has no successful installation", checksum)
	}
	current, err := readLifecycle(st, install.ID())
	if err != nil {
		return nil, err
	}
	plan := &UpgradePlan{Install: install, current: current, target: target}
	if changeID := current.UpgradeChanges[target]; changeID != "" {
		plan.Existing = st.Change(changeID)
		if plan.Existing == nil {
			return nil, fmt.Errorf("upgrade change %q is missing", changeID)
		}
		return plan, nil
	}
	if current.StopRequested || current.Stopped || current.Removed {
		return nil, fmt.Errorf("charm %q is stopping or removed", checksum)
	}
	if pending, err := Upgrading(install); err != nil {
		return nil, err
	} else if pending {
		return nil, fmt.Errorf("charm %q has an outstanding upgrade", checksum)
	}
	start := st.Task(current.StartTask)
	if !current.Started || start == nil || start.Status() != state.DoneStatus {
		return nil, fmt.Errorf("charm %q must be started successfully before upgrade", checksum)
	}
	active := current.ActiveSHA256
	if active == "" {
		active = checksum
	}
	if target == active || target == checksum {
		return nil, fmt.Errorf("charm %q cannot upgrade to its active or original artifact", checksum)
	}
	for _, task := range st.Tasks() {
		var sha string
		id, _ := installationID(task)
		related := id == install.ID() || (task.Get("charm-sha256", &sha) == nil && sha == checksum)
		if related && task.Status() != state.DoneStatus {
			return nil, fmt.Errorf("charm %q has outstanding work; upgrade requires an idle installation", checksum)
		}
	}
	return plan, nil
}

// Record reserves the validated lifecycle and remembers the target's change.
// Call immediately after constructing its tasks, without releasing shared state.
func (p *UpgradePlan) Record(change *state.Change, deployment, configured *state.Task) {
	if p.current.UpgradeChanges == nil {
		p.current.UpgradeChanges = make(map[string]string)
	}
	p.current.UpgradeChanges[p.target] = change.ID()
	p.current.UpgradeChange = change.ID()
	p.current.UpgradeTask = deployment.ID()
	p.current.UpgradeConfigTask = configured.ID()
	p.Install.State().Set("charm-lifecycle-"+p.Install.ID(), p.current)
}

// Upgrading reports an outstanding upgrade, retaining the fence on failure/abort.
// All exported task/lifecycle helpers in this file require the shared state lock.
func Upgrading(task *state.Task) (bool, error) {
	id, err := installationID(task)
	if err != nil {
		return false, err
	}
	current, err := readLifecycle(task.State(), id)
	if err != nil || current.UpgradeChange == "" {
		return false, err
	}
	configured := task.State().Task(current.UpgradeConfigTask)
	if configured == nil {
		return false, fmt.Errorf("upgrade config task %q is missing", current.UpgradeConfigTask)
	}
	return configured.Status() != state.DoneStatus, nil
}

// InUpgrade identifies tasks belonging to the currently reserved transition.
func InUpgrade(task *state.Task) bool {
	id, err := installationID(task)
	if err != nil || task.Change() == nil {
		return false
	}
	current, err := readLifecycle(task.State(), id)
	return err == nil && current.UpgradeChange == task.Change().ID()
}

// ActiveDirectory resolves execution independently of historical predecessor paths.
func ActiveDirectory(task *state.Task, fallback string) (string, error) {
	id, err := installationID(task)
	if err != nil {
		return "", err
	}
	current, err := readLifecycle(task.State(), id)
	if err == nil && current.ActiveDir != "" {
		return current.ActiveDir, nil
	}
	return fallback, err
}

// UpgradeSource returns the current mutable tree, artifact, and stable hook identity.
// The identity is empty before the first upgrade of an older local installation.
func UpgradeSource(task *state.Task) (dir, checksum, unitName string, err error) {
	id, err := installationID(task)
	if err != nil {
		return "", "", "", err
	}
	current, err := readLifecycle(task.State(), id)
	if err != nil {
		return "", "", "", err
	}
	if current.UpgradeTask != task.ID() || !InUpgrade(task) || current.StopRequested {
		return "", "", "", fmt.Errorf("deployment does not own the requested upgrade")
	}
	install := task.State().Task(id)
	if install == nil {
		return "", "", "", fmt.Errorf("upgrade installation %q is missing", id)
	}
	if err := install.Get("charm-install-path", &dir); err != nil {
		return "", "", "", err
	}
	if err := install.Get("charm-sha256", &checksum); err != nil {
		return "", "", "", err
	}
	if current.ActiveDir != "" {
		dir, checksum = current.ActiveDir, current.ActiveSHA256
	}
	return dir, checksum, current.UnitName, nil
}

// ActivateUpgrade checkpoints active selection after task-owned filesystem publication.
// Reentry after publication is safe; no charm hook runs before this task is Done.
func ActivateUpgrade(task *state.Task, dir, checksum, unitName string) error {
	if _, _, _, err := UpgradeSource(task); err != nil {
		return err
	}
	id, _ := installationID(task)
	current, err := readLifecycle(task.State(), id)
	if err != nil {
		return err
	}
	var target string
	if err := task.Get("upgrade-to-sha256", &target); err != nil {
		return err
	}
	if target != checksum || dir == "" || unitName == "" {
		return errors.New("invalid prepared upgrade revision")
	}
	if current.UnitName != "" && current.UnitName != unitName {
		return errors.New("upgrade cannot change the installation unit identity")
	}
	current.ActiveDir, current.ActiveSHA256 = dir, checksum
	current.UnitName = unitName
	task.State().Set("charm-lifecycle-"+id, current)
	task.Set("charm-install-path", dir)
	return nil
}
