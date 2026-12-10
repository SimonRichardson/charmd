package runtimestate

import (
	"time"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// newStatusClock supplies the runtime manager's clock and deadline wakeups.
// Spread overlays this provider in its separate clock-controlled test binary.
func newStatusClock(st *state.State) (func() time.Time, func(time.Duration)) {
	return time.Now, st.EnsureBefore
}
