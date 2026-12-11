package cli

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/canonical/go-flags"

	"github.com/SimonRichardson/charmd/client"
	"github.com/SimonRichardson/charmd/internals/config"
)

const cmdInstallSummary = "Install a charm"
const cmdInstallDescription = `
The install command creates a change that fetches and installs a SHA-addressed
charm archive.

Use --dir (or -d) to move the SHA-named archive and its .manifest from a local
directory into the configured charm source before submitting the install request.
`

type cmdInstall struct {
	client *client.Client
	Dir    string `short:"d" long:"dir" value-name:"directory" description:"Move the archive and manifest from this directory into the configured local charm source"`

	Positional struct {
		SHA256 string `positional-arg-name:"<sha256>" required:"1"`
	} `positional-args:"yes"`
}

// init registers the charm installation command.
func init() {
	AddCommand(&CmdInfo{
		Name:        "install",
		Summary:     cmdInstallSummary,
		Description: cmdInstallDescription,
		New: func(opts *CmdOptions) flags.Commander {
			return &cmdInstall{client: opts.Client}
		},
	})
}

// Execute creates the asynchronous charm installation change.
func (cmd *cmdInstall) Execute(args []string) error {
	if len(args) > 0 {
		return ErrExtraArgs
	}
	if len(cmd.Positional.SHA256) != 64 {
		return fmt.Errorf("invalid SHA-256 checksum %q", cmd.Positional.SHA256)
	}
	if _, err := hex.DecodeString(cmd.Positional.SHA256); err != nil {
		return fmt.Errorf("invalid SHA-256 checksum %q", cmd.Positional.SHA256)
	}
	if cmd.Dir != "" {
		if err := stageInstallCharm(cmd.Dir, cmd.Positional.SHA256); err != nil {
			return err
		}
	}
	change, err := cmd.client.InstallCharm(client.InstallCharmOptions{
		SHA256: cmd.Positional.SHA256,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(Stdout, "Change %s created.\n", change)
	return err
}

// stageInstallCharm publishes local artifacts where the daemon already fetches them.
func stageInstallCharm(directory, checksum string) error {
	cfg, err := config.Load(runtimePaths().config)
	if err != nil {
		return err
	}
	destination := cfg.Services.CharmAPI.Path
	if destination == "" {
		return fmt.Errorf("--dir requires a local services.charm-api.path in configuration")
	}
	names := []string{checksum, checksum + ".manifest"}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(directory, name)); err != nil {
			return fmt.Errorf("stage charm: %w", err)
		}
	}
	if err := os.MkdirAll(destination, 0755); err != nil {
		return fmt.Errorf("create local charm source: %w", err)
	}
	for _, name := range names {
		if err := os.Rename(filepath.Join(directory, name), filepath.Join(destination, name)); err != nil {
			return fmt.Errorf("stage charm: %w", err)
		}
	}
	return nil
}
