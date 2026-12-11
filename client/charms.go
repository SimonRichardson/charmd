package client

import (
	"bytes"
	"context"
	"encoding/json"
)

// InstallCharmOptions identifies the charm archive to install.
type InstallCharmOptions struct {
	// SHA256 identifies the charm archive to install.
	SHA256 string
}

// InstallCharm creates a change that fetches and installs a charm.
func (client *Client) InstallCharm(options InstallCharmOptions) (string, error) {
	return client.charmAction("install", options.SHA256, "")
}

// StopCharmOptions identifies the latest successful installation to stop.
type StopCharmOptions struct {
	SHA256 string
}

// StopCharm requests terminal local lifecycle stop and returns its change ID.
func (client *Client) StopCharm(options StopCharmOptions) (string, error) {
	return client.charmAction("stop", options.SHA256, "")
}

// RemoveCharmOptions identifies the latest successful installation to remove.
type RemoveCharmOptions struct {
	SHA256 string
}

// RemoveCharm requests removal after successful stop and returns its change ID.
func (client *Client) RemoveCharm(options RemoveCharmOptions) (string, error) {
	return client.charmAction("remove", options.SHA256, "")
}

// UpgradeCharmOptions selects an original installation and its new artifact.
// SHA256 remains the installation's selector after an upgrade.
type UpgradeCharmOptions struct {
	SHA256    string
	NewSHA256 string
}

// UpgradeCharm requests upgrade-charm followed by configuration on the new revision.
func (client *Client) UpgradeCharm(options UpgradeCharmOptions) (string, error) {
	return client.charmAction("upgrade", options.SHA256, options.NewSHA256)
}

func (client *Client) charmAction(action, checksum, target string) (string, error) {
	payload := struct {
		Action    string `json:"action"`
		SHA256    string `json:"sha256"`
		NewSHA256 string `json:"new-sha256,omitempty"`
	}{
		Action: action, SHA256: checksum, NewSHA256: target,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	resp, err := client.Requester().Do(context.Background(), &RequestOptions{
		Type:   AsyncRequest,
		Method: "POST",
		Path:   "/v1/charms",
		Body:   bytes.NewReader(data),
	})
	if err != nil {
		return "", err
	}
	return resp.ChangeID, nil
}
