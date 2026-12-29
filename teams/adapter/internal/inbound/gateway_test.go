package inbound

import (
	"encoding/json"
	"testing"

	"teams-adapter/internal/config"
)

// The status names the gateway that this service speaks to, by its scheme and
// host alone: an operator compares it before a one-use code goes to the box.
func TestStatusNamesTheGatewaysOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://gateway.example.com":                    "https://gateway.example.com",
		"HTTPS://Gateway.Example.COM/":                   "https://gateway.example.com",
		"https://gateway.example.com:443":                "https://gateway.example.com",
		"https://gateway.example.com:8443/a/path":        "https://gateway.example.com:8443",
		"http://127.0.0.1:80":                            "http://127.0.0.1",
		"http://127.0.0.1:8080":                          "http://127.0.0.1:8080",
		"":                                               "",
		"gateway.example.com":                            "",
		"http://gateway.example.com":                     "",
		"https://someone:made-up@gateway.example.com":    "",
		"https://gateway.example.com/?key=made-up":       "",
		"https://gateway.example.com/#made-up-fragment":  "",
		"https://gateway.example.com:made-up-not-a-port": "",
	} {
		r := New(config.Config{GatewayURL: raw, Credential: "a-file"}, nil, nil)
		body, err := json.Marshal(r.Status())
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ Gateway *string }
		if err := json.Unmarshal(body, &got); err != nil || got.Gateway == nil || *got.Gateway != want {
			t.Errorf("%q: the status says %s, want the gateway %q", raw, body, want)
		}
	}
}
