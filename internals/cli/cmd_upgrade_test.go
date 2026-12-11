package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/canonical/tc"

	"github.com/SimonRichardson/charmd/client"
	"github.com/SimonRichardson/charmd/internals/cli"
)

func (s *CharmdSuite) TestUpgrade(c *tc.C) {
	checksum, target := strings.Repeat("a", 64), strings.Repeat("b", 64)
	s.RedirectClientToTestServer(func(w http.ResponseWriter, request *http.Request) {
		c.Check(request.Method, tc.Equals, http.MethodPost)
		c.Check(request.URL.Path, tc.Equals, "/v1/charms")
		var body map[string]any
		c.Assert(json.NewDecoder(request.Body).Decode(&body), tc.IsNil)
		c.Check(body, tc.DeepEquals, map[string]any{"action": "upgrade", "sha256": checksum, "new-sha256": target})
		w.Header().Set("Content-Type", "application/json")
		_, err := fmt.Fprint(w, `{"status-code":202,"type":"async","change":"42"}`)
		c.Check(err, tc.IsNil)
	})
	api, err := client.New(&client.Config{BaseURL: s.server.URL})
	c.Assert(err, tc.IsNil)
	c.Assert(cli.RunWithSocket([]string{"upgrade", checksum, target}, api, s.socket, s.stdout, s.stderr), tc.IsNil)
	c.Check(s.Stdout(), tc.Equals, "Change 42 created.\n")
	c.Check(s.Stderr(), tc.Equals, "")
}

func (s *CharmdSuite) TestUpgradeRejectsInvalidArguments(c *tc.C) {
	sha := strings.Repeat("a", 64)
	for _, args := range [][]string{
		{"upgrade"}, {"upgrade", sha}, {"upgrade", "bad", sha},
		{"upgrade", sha, "bad"}, {"upgrade", sha, strings.Repeat("z", 64)},
		{"upgrade", sha, sha, "extra"},
	} {
		c.Check(cli.RunWithSocket(args, nil, s.socket, s.stdout, s.stderr), tc.NotNil, tc.Commentf("args %q", args))
	}
}

func (s *CharmdSuite) TestUpgradePropagatesDaemonError(c *tc.C) {
	s.RedirectClientToTestServer(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, err := fmt.Fprint(w, `{"status-code":400,"type":"error","result":{"message":"outstanding upgrade"}}`)
		c.Check(err, tc.IsNil)
	})
	_, err := cli.ParserForTest().ParseArgs([]string{"upgrade", strings.Repeat("a", 64), strings.Repeat("b", 64)})
	c.Check(err, tc.ErrorMatches, ".*outstanding upgrade.*")
	c.Check(s.Stdout(), tc.Equals, "")
}
