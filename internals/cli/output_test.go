package cli

import (
	"errors"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/client"
)

type outputSuite struct{}

var _ = tc.InternalSuite(&outputSuite{})

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func (*outputSuite) TestNoticeTextWriteErrors(c *tc.C) {
	want := errors.New("output failed")
	old := Stdout
	Stdout = failingWriter{want}
	defer func() { Stdout = old }()

	notice := &client.Notice{ID: "1", Type: client.CustomNotice, Key: "test"}
	c.Check((&cmdNotice{}).writeText(notice), tc.ErrorIs, want)
	// The table buffers writes, so this also checks that Flush errors propagate.
	c.Check((&cmdNotices{}).writeText([]*client.Notice{notice}), tc.ErrorIs, want)
}
