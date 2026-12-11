package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/canonical/tc"
	"gopkg.in/yaml.v3"

	"github.com/SimonRichardson/charmd/client"
	"github.com/SimonRichardson/charmd/internals/charmapi"
	"github.com/SimonRichardson/charmd/internals/cli"
	"github.com/SimonRichardson/charmd/internals/config"
	"github.com/SimonRichardson/charmd/internals/configapi"
	"github.com/SimonRichardson/charmd/internals/daemon"
	"github.com/SimonRichardson/charmd/internals/leadershipapi"
	"github.com/SimonRichardson/charmd/internals/overlord"
)

func (s *CharmdSuite) TestInstall(c *tc.C) {
	s.RedirectClientToTestServer(func(w http.ResponseWriter, request *http.Request) {
		c.Check(request.Method, tc.Equals, http.MethodPost)
		c.Check(request.URL.Path, tc.Equals, "/v1/charms")
		var body map[string]any
		c.Assert(json.NewDecoder(request.Body).Decode(&body), tc.IsNil)

		c.Check(body, tc.DeepEquals, map[string]any{
			"action": "install",
			"sha256": "0123456789abcdef0123456789abcdef" +
				"0123456789abcdef0123456789abcdef",
		})
		w.Header().Set("Content-Type", "application/json")
		_, err := fmt.Fprint(w, `{"status-code":202,"type":"async","change":"1"}`)
		c.Check(err, tc.IsNil)
	})

	rest, err := cli.ParserForTest().ParseArgs([]string{
		"install", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	c.Assert(err, tc.IsNil)

	c.Check(rest, tc.HasLen, 0)
	c.Check(s.Stdout(), tc.Equals, "Change 1 created.\n")
	c.Check(s.Stderr(), tc.Equals, "")
}

func (s *CharmdSuite) TestInstallRejectsMissingOrInvalidChecksum(c *tc.C) {
	for _, args := range [][]string{
		{"install"},
		{"install", "bad"},
	} {
		_, err := cli.ParserForTest().ParseArgs(args)
		c.Check(err, tc.NotNil, tc.Commentf("args %q", args))
	}
}

func (s *CharmdSuite) TestInstallFromDirectory(c *tc.C) {
	s.testInstallFromDirectory(c, "--dir")
}

func (s *CharmdSuite) TestInstallFromDirectoryShortFlag(c *tc.C) {
	s.testInstallFromDirectory(c, "-d")
}

func (s *CharmdSuite) testInstallFromDirectory(c *tc.C, flag string) {
	checksum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	source := c.MkDir()
	destination := filepath.Join(c.MkDir(), "configured-source")
	writeInstallSourceConfig(c, config.Endpoint{Path: destination})
	files := map[string]string{checksum: "archive bytes", checksum + ".manifest": "name: local-test\n"}
	for name, content := range files {
		c.Assert(os.WriteFile(filepath.Join(source, name), []byte(content), 0644), tc.IsNil)
	}
	s.RedirectClientToTestServer(func(w http.ResponseWriter, request *http.Request) {
		for name, content := range files {
			data, err := os.ReadFile(filepath.Join(destination, name))
			c.Check(err, tc.IsNil)
			c.Check(string(data), tc.Equals, content)
			_, err = os.Stat(filepath.Join(source, name))
			c.Check(os.IsNotExist(err), tc.IsTrue)
		}
		var body map[string]any
		c.Assert(json.NewDecoder(request.Body).Decode(&body), tc.IsNil)
		c.Check(body, tc.DeepEquals, map[string]any{"action": "install", "sha256": checksum})
		_, err := fmt.Fprint(w, `{"status-code":202,"type":"async","change":"1"}`)
		c.Check(err, tc.IsNil)
	})
	api, err := client.New(&client.Config{BaseURL: s.server.URL})
	c.Assert(err, tc.IsNil)
	cwd, err := os.Getwd()
	c.Assert(err, tc.IsNil)
	relative, err := filepath.Rel(cwd, source)
	c.Assert(err, tc.IsNil)
	args := []string{"install", flag, relative, checksum}
	if flag == "-d" {
		args = []string{"install", checksum, flag, relative}
	}
	c.Assert(cli.RunWithClient(args, api, s.stdout, s.stderr), tc.IsNil)
	c.Check(s.Stdout(), tc.Equals, "Change 1 created.\n")
}

func (s *CharmdSuite) TestInstallDirectoryMissingManifestPreservesArchive(c *tc.C) {
	checksum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	source := c.MkDir()
	destination := filepath.Join(c.MkDir(), "source")
	writeInstallSourceConfig(c, config.Endpoint{Path: destination})
	c.Assert(os.WriteFile(filepath.Join(source, checksum), []byte("archive"), 0644), tc.IsNil)
	_, err := cli.ParserForTest().ParseArgs([]string{"install", "--dir", source, checksum})
	c.Assert(err, tc.ErrorMatches, `stage charm: .*\.manifest: no such file or directory`)
	data, err := os.ReadFile(filepath.Join(source, checksum))
	c.Assert(err, tc.IsNil)
	c.Check(string(data), tc.Equals, "archive")
	_, err = os.Stat(destination)
	c.Check(os.IsNotExist(err), tc.IsTrue)
}

func (s *CharmdSuite) TestInstallDirectoryRequiresLocalSource(c *tc.C) {
	writeInstallSourceConfig(c, config.Endpoint{URL: "https://charms.example.test"})
	_, err := cli.ParserForTest().ParseArgs([]string{
		"install", "-d", c.MkDir(), "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	c.Check(err, tc.ErrorMatches, `--dir requires a local services.charm-api.path in configuration`)
}

func writeInstallSourceConfig(c *tc.C, endpoint config.Endpoint) {
	directory := c.MkDir()
	previous, wasSet := os.LookupEnv("CHARMD")
	c.Cleanup(func() {
		if wasSet {
			c.Check(os.Setenv("CHARMD", previous), tc.IsNil)
		} else {
			c.Check(os.Unsetenv("CHARMD"), tc.IsNil)
		}
	})
	c.Assert(os.Setenv("CHARMD", directory), tc.IsNil)
	data, err := yaml.Marshal(config.Config{Services: config.Services{
		CharmAPI:      endpoint,
		ConfigAPI:     config.Endpoint{URL: "https://config.example.test"},
		LeadershipAPI: config.Endpoint{URL: "https://leadership.example.test"},
	}})
	c.Assert(err, tc.IsNil)
	c.Assert(os.WriteFile(filepath.Join(directory, "config.yaml"), data, 0644), tc.IsNil)
}

func (s *CharmdSuite) TestInstallCreatesDaemonChange(c *tc.C) {
	charmClient, err := charmapi.New(config.Endpoint{Path: c.MkDir()})
	c.Assert(err, tc.IsNil)

	statePath := filepath.Join(c.MkDir(), "state.json")
	configAPI, err := configapi.New(config.Endpoint{URL: "https://config.example.test"})
	c.Assert(err, tc.IsNil)

	o, err := overlord.New(&overlord.Options{
		StatePath:     statePath,
		CharmAPI:      charmClient,
		LeadershipAPI: newLeadershipClient(c), ConfigAPI: configAPI,
	})
	c.Assert(err, tc.IsNil)

	defer o.Stop()

	server := httptest.NewServer(daemon.New(o).Handler())
	defer server.Close()
	api, err := client.New(&client.Config{BaseURL: server.URL})
	c.Assert(err, tc.IsNil)

	var stdout, stderr bytes.Buffer
	err = cli.RunWithClient(
		[]string{"install", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		api, &stdout, &stderr,
	)
	c.Assert(err, tc.IsNil)

	c.Check(stderr.String(), tc.Equals, "")
	c.Check(stdout.String(), tc.Matches, `Change [0-9]+ created\.\n`)

	st := o.State()
	st.Lock()
	defer st.Unlock()
	changes := st.Changes()
	c.Assert(changes, tc.HasLen, 1)

	c.Check(changes[0].Kind(), tc.Equals, "install-charm")
}

// newLeadershipClient supplies a required service without starting network activity.
func newLeadershipClient(c *tc.C) leadershipapi.Client {
	client, err := leadershipapi.New(config.Endpoint{URL: "https://leadership.example.test"})
	c.Assert(err, tc.IsNil)

	return client
}
