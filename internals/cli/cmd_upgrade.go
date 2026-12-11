package cli

import (
	"encoding/hex"
	"fmt"

	"github.com/canonical/go-flags"

	"github.com/SimonRichardson/charmd/client"
)

const cmdUpgradeSummary = "Upgrade a charm"
const cmdUpgradeDescription = `
The upgrade command activates a new archive for the latest successfully started
installation selected by its original SHA-256 checksum. It runs upgrade-charm then
config-changed, preserving lifecycle and charm-written data. Continue using the
original checksum for service configuration and subsequent lifecycle commands.
The installation must be idle. Repeating a target returns its original change,
including after failure; it does not retry a hook or roll back a revision.
`

type cmdUpgrade struct {
	client     *client.Client
	Positional struct {
		SHA256    string `positional-arg-name:"<sha256>" required:"1"`
		NewSHA256 string `positional-arg-name:"<new-sha256>" required:"1"`
	} `positional-args:"yes"`
}

func init() {
	AddCommand(&CmdInfo{
		Name: "upgrade", Summary: cmdUpgradeSummary, Description: cmdUpgradeDescription,
		New: func(opts *CmdOptions) flags.Commander { return &cmdUpgrade{client: opts.Client} },
	})
}

func (cmd *cmdUpgrade) Execute(args []string) error {
	if len(args) > 0 {
		return ErrExtraArgs
	}
	for _, checksum := range []string{cmd.Positional.SHA256, cmd.Positional.NewSHA256} {
		if len(checksum) != 64 {
			return fmt.Errorf("invalid SHA-256 checksum %q", checksum)
		}
		if _, err := hex.DecodeString(checksum); err != nil {
			return fmt.Errorf("invalid SHA-256 checksum %q", checksum)
		}
	}
	change, err := cmd.client.UpgradeCharm(client.UpgradeCharmOptions{
		SHA256: cmd.Positional.SHA256, NewSHA256: cmd.Positional.NewSHA256,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(Stdout, "Change %s created.\n", change)
	return err
}
