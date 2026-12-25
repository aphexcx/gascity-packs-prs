// Package fakegraph stands in for Microsoft Graph's calls about a chat and
// its members, for tests. It answers with Microsoft's own example bodies
// (examples/SOURCES.md) and never talks to Microsoft.
package fakegraph

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

//go:embed examples/*.json
var examples embed.FS

// Example returns one of Microsoft's example bodies, decoded.
func Example(t testing.TB, name string) map[string]any {
	t.Helper()
	raw, err := examples.ReadFile("examples/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Call is one request that could change something at Microsoft.
type Call struct {
	Path string
	Body map[string]any
}

// Graph keeps one one-to-one chat and makes a new group on every request, as
// Microsoft says it does.
type Graph struct {
	mu      sync.Mutex
	calls   []Call
	groups  int
	sent    int
	next    http.HandlerFunc
	members []any
}

// Answer makes every later start or add get h's answer instead, after the
// call is recorded. Nil restores Microsoft's own answers.
func (g *Graph) Answer(h http.HandlerFunc) {
	g.mu.Lock()
	g.next = h
	g.mu.Unlock()
}

// SetMembers replaces the members every chat lists.
func (g *Graph) SetMembers(members []any) {
	g.mu.Lock()
	g.members = members
	g.mu.Unlock()
}

// Calls returns the starts and adds received, in order.
func (g *Graph) Calls() []Call {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Call(nil), g.calls...)
}

func (g *Graph) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	chat, tail, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1.0/chats"), "/members")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1.0/chats":
		body, answered := g.record(w, r)
		if answered {
			return
		}
		name := "start-one-to-one-with-outsider"
		if body["chatType"] == "group" {
			name = "start-group"
		}
		raw, _ := examples.ReadFile("examples/" + name + ".response.json")
		var reply map[string]any
		_ = json.Unmarshal(raw, &reply)
		if name == "start-group" {
			g.mu.Lock()
			if g.groups++; g.groups > 1 {
				reply["id"] = fmt.Sprintf("19:group-%d@thread.v2", g.groups)
			}
			g.mu.Unlock()
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(reply)
	case r.Method == http.MethodPost && chat != "" && tail == "" && strings.HasSuffix(r.URL.Path, "/members"):
		if _, answered := g.record(w, r); !answered {
			w.Header().Set("Location", "/chats"+chat+"/members/example-membership")
			w.WriteHeader(http.StatusCreated)
		}
	case r.Method == http.MethodGet && chat != "" && strings.HasSuffix(r.URL.Path, "/members"):
		g.mu.Lock()
		members := g.members
		g.mu.Unlock()
		if members != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"value": members})
			return
		}
		raw, _ := examples.ReadFile("examples/members.response.json")
		_, _ = w.Write(raw)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/messages"):
		_, _ = io.WriteString(w, `{"value":[]}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
		g.mu.Lock()
		g.sent++
		id := g.sent
		g.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"id":"sent-%d"}`, id)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (g *Graph) record(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	g.mu.Lock()
	g.calls = append(g.calls, Call{Path: r.URL.Path, Body: body})
	next := g.next
	g.mu.Unlock()
	if next != nil {
		next(w, r)
	}
	return body, next != nil
}
