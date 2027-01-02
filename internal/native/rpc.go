package native

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
)

var hostPattern = regexp.MustCompile(`^[a-zA-Z0-9._:%-]{1,253}$`)

type rpcTarget struct {
	Host string `json:"host"`
	Port uint16 `json:"port"`
}

type rpcInput struct {
	Session    string         `json:"sessionID"`
	Connection string         `json:"connectionID"`
	Request    string         `json:"requestID"`
	Version    int            `json:"version"`
	Protocol   int            `json:"protocol"`
	Tunnel     string         `json:"tunnelID"`
	Data       []byte         `json:"data"`
	State      jsontext.Value `json:"state"`
	Outcome    jsontext.Value `json:"outcome"`
	Target     rpcTarget      `json:"target"`
	Ports      []uint16       `json:"ports"`
}

type rpcEnvelope struct {
	Input rpcInput `json:"input"`
}

// RPCSession reads the resource binding before a plugin can act. OpenCode
// checks action, tab and result schemas and owns the attachment and grant.
// Reject duplicate fields so both sides see exactly the same session.
func RPCSession(domain, method string, body []byte) (string, error) {
	var payload rpcEnvelope
	if !slices.Contains(RPC[domain], method) || json.Unmarshal(body, &payload) != nil {
		return "", ErrArgument
	}
	in := payload.Input
	if in.Session == "" || domain == "experimental.browser" && in.Connection == "" {
		return "", ErrArgument
	}
	var valid bool
	switch method {
	case "get":
		valid = true
	case "attach":
		valid = in.Version == 4
	case "state":
		valid = in.State.Kind() == '{'
	case "command":
		valid = in.Request != ""
	case "result":
		valid = in.Request != "" && in.Outcome.Kind() == '{'
	case "tunnel.ticket":
		valid = in.Protocol == 1
	case "tunnel.grant", "tunnel.open":
		valid = hostPattern.MatchString(in.Target.Host) && in.Target.Port != 0 && !slices.Contains(in.Ports, 0)
	case "tunnel.read", "tunnel.close":
		valid = in.Tunnel != ""
	case "tunnel.write":
		valid = in.Tunnel != "" && in.Data != nil && len(in.Data) <= 64<<10
	}
	if !valid {
		return "", ErrArgument
	}
	return in.Session, nil
}
