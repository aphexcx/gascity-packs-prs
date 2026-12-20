package config

import (
	"strings"
	"testing"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestAMissingKeyholderSocketIsNamed(t *testing.T) {
	_, err := Load(env(map[string]string{"HOME": "/example-home"}))
	if err == nil || !strings.Contains(err.Error(), "missing required key TEAMS_KEYHOLDER_SOCKET") {
		t.Fatalf("Load without the socket = %v", err)
	}
}

func TestDefaultsAndPlaces(t *testing.T) {
	for name, tc := range map[string]struct {
		env           map[string]string
		state, socket string
	}{
		"gc service": {map[string]string{"GC_SERVICE_SECRETS_DIR": "/city/.gc/services/teams/secrets", "GC_SERVICE_SOCKET": "/run/teams.sock"},
			"/city/.gc/services/teams/state.json", "/run/teams.sock"},
		"explicit env file": {map[string]string{"GC_TEAMS_ADAPTER_ENV": "/srv/teams/env", "GC_SERVICE_SECRETS_DIR": "/unused"},
			"/srv/teams/state.json", "/srv/teams/adapter.sock"},
		"home": {map[string]string{"HOME": "/example-home"},
			"/example-home/.config/gc-teams-adapter/state.json", "/example-home/.config/gc-teams-adapter/adapter.sock"},
		"state override": {map[string]string{"TEAMS_STATE_FILE": "/var/teams/s.json", "HOME": "/example-home"},
			"/var/teams/s.json", "/var/teams/adapter.sock"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.env["TEAMS_KEYHOLDER_SOCKET"] = "/run/kh.sock"
			c, err := Load(env(tc.env))
			if err != nil {
				t.Fatal(err)
			}
			if c.StateFile != tc.state || c.ServiceSocket != tc.socket {
				t.Fatalf("state %q socket %q; want %q %q", c.StateFile, c.ServiceSocket, tc.state, tc.socket)
			}
			if c.Agent != "mayor" || c.GraphBase != "https://graph.microsoft.com" || c.KeyholderSocket != "/run/kh.sock" {
				t.Fatalf("config %+v", c)
			}
		})
	}
}

func TestSupervisedServiceCanRegisterWithOnlyItsMountPath(t *testing.T) {
	c, err := Load(env(map[string]string{"TEAMS_KEYHOLDER_SOCKET": "/run/kh.sock", "HOME": "/h",
		"GC_SERVICE_URL_PREFIX": "/v0/city/test/svc/teams"}))
	if err != nil || c.CityName != "test" || c.APIBase != "http://127.0.0.1:8372" {
		t.Fatalf("city %q API %q error %v", c.CityName, c.APIBase, err)
	}
}

func TestAgentAndGraphBaseOverrides(t *testing.T) {
	c, err := Load(env(map[string]string{"TEAMS_KEYHOLDER_SOCKET": "/run/kh.sock", "HOME": "/h",
		"TEAMS_AGENT": "ops", "TEAMS_GRAPH_API_BASE": "http://127.0.0.1:9/"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Agent != "ops" || c.GraphBase != "http://127.0.0.1:9" {
		t.Fatalf("config %+v", c)
	}
	if _, err := Load(env(map[string]string{"TEAMS_KEYHOLDER_SOCKET": "/run/kh.sock", "HOME": "/h",
		"TEAMS_GRAPH_API_BASE": "http://graph.example.test"})); err == nil {
		t.Fatal("a plain-http Graph base off loopback was accepted")
	}
}
