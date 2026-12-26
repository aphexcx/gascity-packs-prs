package gcclient

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/wire"
)

var logStart = time.Date(2026, 11, 10, 20, 0, 0, 0, time.UTC)

func logOf(n int) []json.RawMessage {
	var log []json.RawMessage
	for i := range n {
		log = append(log, json.RawMessage(fmt.Sprintf(`{"n":%d,"timestamp":%q}`, i, logStart.Add(time.Duration(i)*time.Second).Format(time.RFC3339))))
	}
	return log
}

// A log is read back to the asked time over gc's pages, in order, no further.
func TestSessionLogReadsBackToTheAskedTime(t *testing.T) {
	gc := fakegc.New(t)
	gc.Configure(func(s *fakegc.Server) { s.SessionLogs = map[string][]json.RawMessage{"example": logOf(170)} })
	c := New(gc.URL(), "examplecity")
	reads := func() (n int) {
		gc.Configure(func(s *fakegc.Server) { n = s.LogReads })
		return n
	}
	for _, tc := range []struct {
		since time.Duration
		reads int
		first int
	}{{165 * time.Second, 1, 120}, {90 * time.Second, 2, 70}, {-time.Hour, 4, 0}} {
		before := reads()
		log, err := c.SessionLog(t.Context(), "example", logStart.Add(tc.since))
		if n := reads() - before; err != nil || n != tc.reads || len(log) != 170-tc.first {
			t.Fatalf("since %s: %d entries in %d reads, %v", tc.since, len(log), n, err)
		}
		for i, raw := range log {
			if !strings.Contains(string(raw), fmt.Sprintf(`"n":%d,`, tc.first+i)) {
				t.Fatalf("entry %d is %s", i, raw)
			}
		}
	}
}

// What is no log is an error, never an empty log: an empty one reads as a seat
// that has not worked.
func TestSessionLogRefusesWhatIsNoLog(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"a terminal's picture": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"format":"text","turns":[]}`) },
		"no session":           func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "private detail", 404) },
		"not JSON":             func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "private detail") },
		"a running session without its log": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"format":"raw","messages":null,"running":true}`)
		},
		"no cursor": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"format":"raw","messages":[],"pagination":{"has_older_messages":true}}`)
		},
		"a cursor that stands still": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"format":"raw","messages":[],"pagination":{"has_older_messages":true,"truncated_before_message":"x"}}`)
		},
		"a log without an end": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"format":"raw","messages":[],"pagination":{"has_older_messages":true,"truncated_before_message":%q}}`, r.URL.Query().Get("before")+"x")
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(answer))
			defer srv.Close()
			log, err := New(srv.URL, "examplecity").SessionLog(t.Context(), "example", logStart)
			if err == nil || log != nil || strings.Contains(err.Error(), "private detail") {
				t.Fatalf("%d entries, %v", len(log), err)
			}
		})
	}
}

func TestSeatNamesTheActiveBinding(t *testing.T) {
	conv := wire.Conversation{ScopeID: "examplecity", Provider: "gchat", AccountID: "example", Kind: "room", ConversationID: "spaces/room"}
	gc := fakegc.New(t)
	gc.Configure(func(s *fakegc.Server) { s.Seats = map[string]string{"spaces/room": "front-desk"} })
	c := New(gc.URL(), "examplecity")
	if seat, err := c.Seat(t.Context(), conv); seat != "front-desk" || err != nil {
		t.Fatalf("%q %v", seat, err)
	}
	conv.ConversationID = "spaces/unbound"
	if seat, err := c.Seat(t.Context(), conv); seat != "" || err != nil {
		t.Fatalf("unbound: %q %v", seat, err)
	}
	for body, want := range map[string]string{
		`{"items":[{"AgentName":"old","Status":"ended"},{"SessionName":"desk-session","SessionID":"s-1","Status":"active"}]}`: "desk-session",
		`{"items":[{"SessionID":"s-1","Status":"active"}]}`:                                                                   "",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		if seat, err := New(srv.URL, "examplecity").Seat(t.Context(), conv); seat != want || err != nil {
			t.Errorf("%q %v, want %q", seat, err, want)
		}
		srv.Close()
	}
}

// A room's log is found by the name of whom it is bound to. A name comes
// before an ID, which a new session of that name does not share.
func TestSeatsNameEveryActiveBinding(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/city/examplecity/extmsg/bindings" || r.URL.Query().Get("conversation_id") != "spaces/room" {
			t.Errorf("asked %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"items":[{"AgentName":"left","Status":"ended"},{"AgentName":"front-desk","SessionID":"example-1","Status":"active"},
			{"SessionName":"helper","SessionID":"example-2","Status":"active"},{"SessionID":"example-3","Status":"active"},{"Status":"active"}]}`))
	}))
	defer s.Close()
	conv := wire.Conversation{ScopeID: "examplecity", Provider: "gchat", AccountID: "default", ConversationID: "spaces/room", Kind: "room"}
	got, err := New(s.URL, "examplecity").Seats(t.Context(), conv)
	if err != nil || !slices.Equal(got, []string{"front-desk", "helper", "example-3"}) {
		t.Fatalf("seats %q, %v", got, err)
	}
	if seat, err := New(s.URL, "examplecity").Seat(t.Context(), conv); err != nil || seat != "front-desk" {
		t.Fatalf("seat %q, %v", seat, err)
	}
}

// Only a message gc had already, for somebody it can reach, is a repeat.
func TestInboundReportsARepeat(t *testing.T) {
	for body, want := range map[string]bool{
		`{"delivery":{"status":"no_route"},"Duplicate":true,"TargetAgentName":"front-desk"}`: true,
		`{"delivery":{"status":"no_route"},"Duplicate":true,"TargetSessionID":"example"}`:    true,
		`{"delivery":{"status":"no_route"},"Duplicate":true}`:                                false,
		`{"delivery":{"status":"delivered"},"TargetAgentName":"front-desk"}`:                 false,
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		r, err := New(s.URL, "examplecity").Inbound(t.Context(), wire.InboundMessage{})
		s.Close()
		if err != nil || r.Repeat != want {
			t.Errorf("%s: repeat %t, %v", body, r.Repeat, err)
		}
	}
}
