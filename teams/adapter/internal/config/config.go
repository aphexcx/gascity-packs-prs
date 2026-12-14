// Package config reads the adapter's settings from its process environment,
// which run.sh fills from the service's secrets file.
package config

import (
	"errors"
	"path/filepath"
	"strings"

	"teams-adapter/internal/graph"
)

// RequiredKeys names every key the secrets file must set.
const RequiredKeys = "TEAMS_KEYHOLDER_SOCKET"

// Config is the adapter's whole configuration. It holds no client id, tenant
// id or secret: the app registration a sign-in goes through is the key
// holder's configuration.
type Config struct {
	KeyholderSocket                  string // TEAMS_KEYHOLDER_SOCKET (required)
	Agent                            string // TEAMS_AGENT, who gets the sign-in notice (default mayor)
	StateFile                        string // TEAMS_STATE_FILE (default beside the secrets)
	ServiceSocket                    string // GC_SERVICE_SOCKET, set by gc (default beside the state file)
	GraphBase                        string // TEAMS_GRAPH_API_BASE (default Microsoft Graph)
	GatewayURL, Credential, Owners   string // ingress origin and local file paths
	City, GCBase                     string // inbound requires explicit city settings
	CityName, APIBase, ServicePrefix string // registration also accepts the supervised proxy mount
}

// Load reads the configuration through getenv.
func Load(getenv func(string) string) (Config, error) {
	value := func(key string) string { return strings.TrimSpace(getenv(key)) }
	c := Config{KeyholderSocket: value("TEAMS_KEYHOLDER_SOCKET"), Agent: value("TEAMS_AGENT"),
		StateFile: value("TEAMS_STATE_FILE"), ServiceSocket: value("GC_SERVICE_SOCKET"),
		CityName: value("GC_CITY_NAME"), APIBase: strings.TrimRight(value("GC_API_BASE_URL"), "/"),
		ServicePrefix: strings.Trim(value("GC_SERVICE_URL_PREFIX"), "/")}
	// gc supplies the proxy mount to a supervised service even when
	// GC_CITY_NAME is only present in command environments.
	if parts := strings.Split(c.ServicePrefix, "/"); len(parts) == 5 && parts[0] == "v0" && parts[1] == "city" && parts[3] == "svc" {
		c.CityName = parts[2]
	}
	if c.APIBase == "" && c.CityName != "" {
		c.APIBase = "http://127.0.0.1:8372"
	}
	if c.KeyholderSocket == "" {
		return Config{}, errors.New("secrets: missing required key TEAMS_KEYHOLDER_SOCKET (the key holder's socket); required keys: " + RequiredKeys)
	}
	if c.Agent == "" {
		c.Agent = "mayor"
	}
	base, err := graph.Base(getenv("TEAMS_GRAPH_API_BASE"))
	if err != nil {
		return Config{}, err
	}
	c.GraphBase = base
	c.GatewayURL = strings.TrimRight(value("TEAMS_GATEWAY_URL"), "/")
	c.Credential = value("TEAMS_GATEWAY_CREDENTIAL")
	c.Owners = value("TEAMS_OWNERS_FILE")
	c.City, c.GCBase = value("GC_CITY_NAME"), strings.TrimRight(value("GC_API_BASE_URL"), "/")
	if c.StateFile == "" {
		switch {
		case value("GC_TEAMS_ADAPTER_ENV") != "":
			c.StateFile = filepath.Join(filepath.Dir(value("GC_TEAMS_ADAPTER_ENV")), "state.json")
		case value("GC_SERVICE_SECRETS_DIR") != "":
			c.StateFile = filepath.Join(filepath.Dir(filepath.Clean(value("GC_SERVICE_SECRETS_DIR"))), "state.json")
		case value("HOME") != "":
			c.StateFile = filepath.Join(value("HOME"), ".config", "gc-teams-adapter", "state.json")
		default:
			return Config{}, errors.New("no place for the state file: set TEAMS_STATE_FILE, GC_SERVICE_SECRETS_DIR or HOME")
		}
	}
	if c.ServiceSocket == "" {
		c.ServiceSocket = filepath.Join(filepath.Dir(c.StateFile), "adapter.sock")
	}
	return c, nil
}
