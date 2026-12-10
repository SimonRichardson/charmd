//go:build spreadclock

// Test-only replacement for runtimestate/timing.go, selected by go build -overlay
// and -tags=spreadclock. Normal builds never use this clock.
package runtimestate

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

func newStatusClock(st *state.State) (func() time.Time, func(time.Duration)) {
	path := filepath.Join(os.Getenv("CHARMD_TEST_ROOT"), "clock")
	now := func() time.Time {
		data, err := os.ReadFile(path)
		if err != nil {
			panic(err)
		}
		nanos, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		if err != nil {
			panic(err)
		}
		return time.Unix(0, nanos)
	}
	schedule := func(delay time.Duration) {
		// Recheck the externally advanced clock through the existing overlord
		// ensure loop. No additional timer, goroutine, or event API is needed.
		st.EnsureBefore(min(delay, 5*time.Millisecond))
	}
	return now, schedule
}
