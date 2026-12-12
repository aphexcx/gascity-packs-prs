// Package graph holds the adapter's Microsoft Graph calls. In this version
// there is one: GET /v1.0/me, which gc teams auth --check uses to prove the
// key holder's token works.
package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultBase is Microsoft Graph's public endpoint.
const DefaultBase = "https://graph.microsoft.com"

// Me is the signed-in user, as /me reports it.
type Me struct {
	ID                string `json:"id"`
	UserPrincipalName string `json:"userPrincipalName"`
}

// Base checks a Graph base address. Empty means DefaultBase. A token is only
// ever sent over HTTPS, or to a loopback address (a local fake).
func Base(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return DefaultBase, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("TEAMS_GRAPH_API_BASE %q is not a base address", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("TEAMS_GRAPH_API_BASE %q: plain http only to a loopback address", raw)
		}
	default:
		return "", fmt.Errorf("TEAMS_GRAPH_API_BASE %q: scheme must be https", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

var client = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// GetMe reads the signed-in user's id and principal name with accessToken.
func GetMe(ctx context.Context, base, accessToken string) (Me, error) {
	base, err := Base(base)
	if err != nil {
		return Me{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1.0/me?$select=id,userPrincipalName", nil)
	if err != nil {
		return Me{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // the URL is safe; keep the message short
		}
		return Me{}, fmt.Errorf("Microsoft Graph /me: %w", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		var failure struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &failure)
		if failure.Error.Code != "" {
			return Me{}, fmt.Errorf("Microsoft Graph /me: HTTP %d %s", res.StatusCode, failure.Error.Code)
		}
		return Me{}, fmt.Errorf("Microsoft Graph /me: HTTP %d", res.StatusCode)
	}
	var me Me
	if err := json.Unmarshal(raw, &me); err != nil || me.ID == "" {
		return Me{}, errors.New("Microsoft Graph /me: the answer named no user")
	}
	return me, nil
}
