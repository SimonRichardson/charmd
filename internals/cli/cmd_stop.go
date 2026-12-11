package cli

import (
	"encoding/hex"
	"fmt"

	"github.com/canonical/go-flags"

	"github.com/SimonRichardson/charmd/client"
)

const cmdStopSummary = "Stop a charm"
const cmdStopDescription = `
The stop command creates a change that stops the latest successful installation
of a SHA-addressed charm. It prevents further ordinary hooks for that installation.
Repeated requests return the original stop change; they do not retry a failed hook.
`

type cmdStop struct {
	client *client.Client

	Positional struct {
		SHA256 string `positional-arg-name:"<sha256>" required:"1"`
	} `positional-args:"yes"`
}

func init() {
	AddCommand(&CmdInfo{
		Name: "stop", Summary: cmdStopSummary, Description: cmdStopDescription,
		New: func(opts *CmdOptions) flags.Commander {
			return &cmdStop{client: opts.Client}
		},
	})
}

// Execute submits bounded work to the daemon, following the install command pattern.
func (cmd *cmdStop) Execute(args []string) error {
	if len(args) > 0 {
		return ErrExtraArgs
	}
	checksum := cmd.Positional.SHA256
	if len(checksum) != 64 {
		return fmt.Errorf("invalid SHA-256 checksum %q", checksum)
	}
	if _, err := hex.DecodeString(checksum); err != nil {
		return fmt.Errorf("invalid SHA-256 checksum %q", checksum)
	}
	change, err := cmd.client.StopCharm(client.StopCharmOptions{SHA256: checksum})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(Stdout, "Change %s created.\n", change)
	return err
}
