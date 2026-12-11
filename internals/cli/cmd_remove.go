package cli

import (
	"encoding/hex"
	"fmt"

	"github.com/canonical/go-flags"

	"github.com/SimonRichardson/charmd/client"
)

const cmdRemoveSummary = "Remove a charm"
const cmdRemoveDescription = `
The remove command creates a change that removes the latest successful installation
of a SHA-addressed charm. An explicit stop must have completed successfully first.
Repeated requests return the original removal change; they do not
retry a failed hook. Cached archives, unpacked files, and history are retained.
`

type cmdRemove struct {
	client *client.Client

	Positional struct {
		SHA256 string `positional-arg-name:"<sha256>" required:"1"`
	} `positional-args:"yes"`
}

func init() {
	AddCommand(&CmdInfo{
		Name: "remove", Summary: cmdRemoveSummary, Description: cmdRemoveDescription,
		New: func(opts *CmdOptions) flags.Commander {
			return &cmdRemove{client: opts.Client}
		},
	})
}

// Execute submits bounded removal work to the daemon.
func (cmd *cmdRemove) Execute(args []string) error {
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
	change, err := cmd.client.RemoveCharm(client.RemoveCharmOptions{SHA256: checksum})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(Stdout, "Change %s created.\n", change)
	return err
}
