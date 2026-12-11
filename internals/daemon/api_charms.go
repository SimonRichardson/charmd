package daemon

import (
	"encoding/json"
	"net/http"

	"github.com/SimonRichardson/charmd/internals/overlord/state"
)

// v1PostCharms decodes lifecycle requests and delegates asynchronous work to managers.
func v1PostCharms(command *Command, request *http.Request) Response {
	var payload struct {
		Action    string `json:"action"`
		SHA256    string `json:"sha256"`
		NewSHA256 string `json:"new-sha256"`
	}
	if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
		return BadRequest("cannot decode request body: %v", err)
	}
	var change *state.Change
	var err error
	switch payload.Action {
	case "install":
		change, err = command.d.overlord.CharmManager().Install(payload.SHA256)
	case "stop":
		change, err = command.d.overlord.RuntimeManager().StopCharm(payload.SHA256)
	case "remove":
		change, err = command.d.overlord.RuntimeManager().RemoveCharm(payload.SHA256)
	case "upgrade":
		change, err = command.d.overlord.CharmManager().Upgrade(payload.SHA256, payload.NewSHA256)
	default:
		return BadRequest("invalid action %q", payload.Action)
	}
	if err != nil {
		return BadRequest("cannot %s charm: %v", payload.Action, err)
	}
	return AsyncResponse(change.ID())
}
