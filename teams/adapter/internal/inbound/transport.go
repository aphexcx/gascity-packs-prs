package inbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"teams-adapter/internal/config"
	"teams-adapter/internal/graph"
)

var httpClient = &http.Client{
	Timeout:       2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}
var credentialPattern = regexp.MustCompile("^tgc_[A-Za-z0-9_-]{43}$")
var errRemote = errors.New("request failed")

type responseCode int

func (responseCode) Error() string { return "unexpected HTTP status" }

// A reason identifies a refusal of this item. A transport or service
// failure remains retryable by the reader and must not authorize an ack.
func retryRefusal(ctx context.Context, attempts int, try func() (string, error)) (string, error) {
	for i := 0; ; i++ {
		reason, err := try()
		if err != nil || reason == "" || i+1 >= attempts {
			return reason, err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second << i):
		}
	}
}

// refusedByGraph begins the reasons below.
const refusedByGraph = "Graph "

// Apply only to individual chats and messages, never account-wide reads.
func readResource(ctx context.Context, read func() error) (string, error) {
	return retryRefusal(ctx, 3, func() (string, error) {
		err := read()
		switch err {
		case responseCode(403):
			return refusedByGraph + "403", nil
		case responseCode(404):
			return refusedByGraph + "404", nil
		}
		return "", err
	})
}

// Do not pass transport errors, URLs, or response text on to the log.
func request(ctx context.Context, method, endpoint, bearer string, body, out any) error {
	_, err := exchange(ctx, method, endpoint, bearer, body, out)
	return err
}

// exchange also returns the header of the answer, or nil when none came.
func exchange(ctx context.Context, method, endpoint, bearer string, body, out any) (http.Header, error) {
	var b io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, errRemote
		}
		b = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, b)
	if err != nil {
		return nil, errRemote
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.Contains(req.URL.Path, "/extmsg/") {
		req.Header.Set("X-GC-Request", "gc-teams-adapter")
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, errRemote
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return res.Header, responseCode(res.StatusCode)
	}
	if out == nil {
		return res.Header, nil
	}
	const limit = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, out) != nil {
		return res.Header, errRemote
	}
	return res.Header, nil
}

func validBase(s string) bool {
	_, err := graph.Base(s)
	return s != "" && err == nil
}

// origin is a base address's scheme and host and nothing else of it, so that
// two spellings of one address are equal. An address that no call would be
// made to is "".
func origin(base string) string {
	u, err := url.Parse(base)
	if err != nil || !validBase(base) {
		return ""
	}
	port := map[string]string{"https": ":443", "http": ":80"}[u.Scheme]
	return u.Scheme + "://" + strings.TrimSuffix(strings.ToLower(u.Host), port)
}

func Enroll(ctx context.Context, c config.Config, code, name string) error {
	if !validBase(c.GatewayURL) || c.Credential == "" || strings.TrimSpace(code) == "" || strings.TrimSpace(name) == "" {
		return errors.New("set TEAMS_GATEWAY_URL and TEAMS_GATEWAY_CREDENTIAL and provide a code and name")
	}
	var out struct{ Credential string }
	if err := request(ctx, "POST", c.GatewayURL+"/v1/enroll", "", map[string]string{"code": code, "name": name}, &out); err != nil || !credentialPattern.MatchString(out.Credential) {
		return errors.New("Teams ingress enrollment failed")
	}
	if err := writePrivate(c.Credential, []byte(out.Credential+"\n")); err != nil {
		return errors.New("could not save the Teams ingress credential")
	}
	return nil
}
func credential(c config.Config) (string, error) {
	if !validBase(c.GatewayURL) {
		return "", errRemote
	}
	info, err := os.Lstat(c.Credential)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 128 {
		return "", errRemote
	}
	data, err := os.ReadFile(c.Credential)
	v := strings.TrimSpace(string(data))
	if err != nil || !credentialPattern.MatchString(v) {
		return "", errRemote
	}
	return v, nil
}

func (r *Reader) gateway(ctx context.Context, method, path string, body, out any) error {
	return request(ctx, method, r.cfg.GatewayURL+"/v1/"+path, r.bearer, body, out)
}

func (r *Reader) graph(ctx context.Context, method, path string, body, out any) error {
	access, err := r.source.Token(ctx)
	if err != nil {
		return errRemote
	}
	return request(ctx, method, r.cfg.GraphBase+"/v1.0/"+path, access, body, out)
}

// Graph next links are absolute. Keep every request on the configured Graph
// origin and on the original collection, including subsequent pages.
func pages[T any](ctx context.Context, r *Reader, path string, visit func(T) error) error {
	collection, _, _ := strings.Cut(path, "?")
	seen := map[string]bool{}
	for path != "" {
		if seen[path] {
			return errRemote
		}
		seen[path] = true
		var page struct {
			Value []T
			Next  string `json:"@odata.nextLink"`
		}
		if err := r.graph(ctx, "GET", path, nil, &page); err != nil {
			return err
		}
		for _, v := range page.Value {
			if err := visit(v); err != nil {
				return err
			}
		}
		if page.Next == "" {
			break
		}
		u, err := url.Parse(page.Next)
		base, e := url.Parse(r.cfg.GraphBase + "/v1.0/" + collection)
		if err != nil || e != nil || u.Scheme != base.Scheme || u.Host != base.Host || u.User != nil || u.Path != base.Path || u.RawQuery == "" {
			return errRemote
		}
		path = collection + "?" + u.RawQuery
	}
	return nil
}
