package charmstate

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/tomb.v2"

	configstate "github.com/SimonRichardson/charmd/internals/overlord/configapi"
	"github.com/SimonRichardson/charmd/internals/overlord/runtimestate"
	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// Upgrade creates a reserved local transition, preserving the install task identity.
func (m *Manager) Upgrade(checksum, target string) (*state.Change, error) {
	m.state.Lock()
	defer m.state.Unlock()
	plan, err := runtimestate.PlanUpgrade(m.state, checksum, target)
	if err != nil {
		return nil, err
	}
	if plan.Existing != nil {
		return plan.Existing, nil
	}
	change := m.state.NewChange("upgrade-charm", fmt.Sprintf("Upgrade charm %q to %q", checksum, target))
	fetch := m.state.NewTask(FetchCharmTask, fmt.Sprintf("Fetch charm %q", target))
	fetch.Set(charmSHA256Key, target)
	fetch.Set("hook-install-task", plan.Install.ID())
	deploy := m.state.NewTask(runtimestate.PrepareUpgradeTask, "Prepare and activate charm revision")
	deploy.Set(charmSHA256Key, checksum)
	deploy.Set("hook-install-task", plan.Install.ID())
	deploy.Set("upgrade-to-sha256", target)
	deploy.WaitFor(fetch)
	before := configstate.FetchTask(m.state, deploy, plan.Install.ID(), checksum)
	upgrade := runtimestate.HookTask(m.state, before, "upgrade-charm")
	after := configstate.FetchTask(m.state, upgrade, plan.Install.ID(), checksum)
	configured := runtimestate.HookTask(m.state, after, "config-changed")
	for _, task := range []*state.Task{fetch, deploy, before, upgrade, after, configured} {
		change.AddTask(task)
	}
	plan.Record(change, deploy, configured)
	m.state.EnsureBefore(0)
	return change, nil
}

// prepareUpgrade reconciles atomic filesystem publication before recording selection.
// Neither filesystem I/O nor potentially large data copies hold shared state.
func (m *Manager) prepareUpgrade(task *state.Task, tomb *tomb.Tomb) error {
	m.state.Lock()
	dir, oldChecksum, err := runtimestate.UpgradeSource(task)
	var target, archive, installID string
	if err == nil {
		err = task.Get("upgrade-to-sha256", &target)
	}
	if err == nil {
		err = task.Get("hook-install-task", &installID)
	}
	if err == nil {
		dependencies := task.WaitTasks()
		if len(dependencies) != 1 {
			err = fmt.Errorf("upgrade deployment requires one fetch task")
		} else {
			err = dependencies[0].Get(charmArchivePathKey, &archive)
		}
	}
	m.state.Unlock()
	if err != nil {
		return err
	}
	ctx := tomb.Context(context.Background())
	destination := filepath.Join(filepath.Dir(m.charmDir), "instances", installID, "revisions", task.ID(), "charm")
	if err := prepareRevision(ctx, dir, filepath.Join(m.charmDir, oldChecksum+".charm"), archive, destination); err != nil {
		if ctx.Err() != nil {
			return &state.Retry{Reason: "upgrade preparation was canceled"}
		}
		return err
	}
	m.state.Lock()
	defer m.state.Unlock()
	return runtimestate.ActivateUpgrade(task, destination, target)
}

// prepareRevision extracts new package content and carries forward untracked data.
// A destination exists only after complete, atomic publication by this deployment.
func prepareRevision(ctx context.Context, source, oldArchive, newArchive, destination string) error {
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("prepared charm revision is not a directory")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(filepath.Dir(destination), ".prepare-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temporary) }()
	prepared := filepath.Join(temporary, "charm")
	if err := unpackArchive(newArchive, prepared); err != nil {
		return err
	}
	old, err := archiveFiles(oldArchive)
	if err != nil {
		return err
	}
	err = filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil || relative == "." {
			return err
		}
		dest := filepath.Join(prepared, relative)
		if info, err := os.Lstat(dest); err == nil {
			// New package content wins collisions; never traverse a package file.
			if entry.IsDir() && !info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		if entry.IsDir() {
			return nil // Create parents only when preserving a file, not obsolete empty dirs.
		}
		if old[filepath.ToSlash(relative)] {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		return copyCharmData(path, dest, entry)
	})
	if err != nil {
		return fmt.Errorf("preserve charm data: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(prepared, destination)
}

func archiveFiles(path string) (map[string]bool, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("open previous charm archive: %w", err)
	}
	defer func() { _ = archive.Close() }()
	files := make(map[string]bool)
	for _, file := range archive.File {
		name := filepath.ToSlash(filepath.Clean(file.Name))
		if !fs.ValidPath(name) {
			return nil, fmt.Errorf("invalid previous charm archive path %q", file.Name)
		}
		if !file.FileInfo().IsDir() {
			files[name] = true
		}
	}
	return files, nil
}

func copyCharmData(source, destination string, entry fs.DirEntry) error {
	if entry.Type()&os.ModeSymlink != 0 {
		target, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(target, destination)
	}
	info, err := entry.Info()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsupported charm data file %q", source)
	}
	reader, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	writer, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(writer, reader)
	closeErr := writer.Close()
	if err != nil {
		return err
	}
	return closeErr
}
