package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/internals/cli"
)

// The CLI uses the same async client request and output convention as install.
func (s *CharmdSuite) TestStop(c *tc.C) {
	checksum := strings.Repeat("a", 64)
	s.RedirectClientToTestServer(func(w http.ResponseWriter, request *http.Request) {
		c.Check(request.Method, tc.Equals, http.MethodPost)
		c.Check(request.URL.Path, tc.Equals, "/v1/charms")
		var body map[string]any
		c.Assert(json.NewDecoder(request.Body).Decode(&body), tc.IsNil)
		c.Check(body, tc.DeepEquals, map[string]any{"action": "stop", "sha256": checksum})
		w.Header().Set("Content-Type", "application/json")
		_, err := fmt.Fprint(w, `{"status-code":202,"type":"async","change":"42"}`)
		c.Check(err, tc.IsNil)
	})
	rest, err := cli.ParserForTest().ParseArgs([]string{"stop", checksum})
	c.Assert(err, tc.IsNil)
	c.Check(rest, tc.HasLen, 0)
	c.Check(s.Stdout(), tc.Equals, "Change 42 created.\n")
	c.Check(s.Stderr(), tc.Equals, "")
}

func (s *CharmdSuite) TestStopRejectsInvalidArguments(c *tc.C) {
	for _, args := range [][]string{
		{"stop"}, {"stop", "bad"}, {"stop", strings.Repeat("z", 64)},
		{"stop", strings.Repeat("a", 64), "extra"},
	} {
		_, err := cli.ParserForTest().ParseArgs(args)
		c.Check(err, tc.NotNil, tc.Commentf("args %q", args))
	}
}

func (s *CharmdSuite) TestStopPropagatesDaemonError(c *tc.C) {
	s.RedirectClientToTestServer(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, err := fmt.Fprint(w, `{"status-code":400,"type":"error","result":{"message":"no successful installation"}}`)
		c.Check(err, tc.IsNil)
	})
	_, err := cli.ParserForTest().ParseArgs([]string{"stop", strings.Repeat("a", 64)})
	c.Check(err, tc.ErrorMatches, ".*no successful installation.*")
	c.Check(s.Stdout(), tc.Equals, "")
}
