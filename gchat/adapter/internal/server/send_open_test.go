package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/wire"
)

// A gc may answer a plain "transient" for a send without having heard the end
// of its own callback, which can still post. These tests hold the record to
// what it can prove, whatever gc says.

// deafGC calls the adapter back for a send, as gc does, and answers that the
// send failed once giveUp returns, with no word of the callback. ended is
// closed when the callback is over; before runs ahead of it.
func (f *fixture) deafGC(t *testing.T, callback context.Context, before func(), giveUp func(ended <-chan struct{})) (gc *gcclient.Client, ended <-chan struct{}) {
	t.Helper()
	over := make(chan struct{})
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out wire.OutboundRequest
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Error(err)
			return
		}
		raw, err := json.Marshal(wire.PublishRequest{SessionID: out.SessionID, Conversation: out.Conversation, Text: out.Text, ReplyToMessageID: out.ReplyToMessageID, IdempotencyKey: out.IdempotencyKey})
		if err != nil {
			t.Error(err)
			return
		}
		before()
		go func() {
			defer close(over)
			f.s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(string(raw))).WithContext(callback))
		}()
		giveUp(over)
		_, _ = io.WriteString(w, `{"Receipt":{"Delivered":false,"FailureKind":"transient"}}`)
	}))
	t.Cleanup(h.Close)
	return gcclient.New(h.URL, "examplecity"), over
}

// saved reads the record of a send from the state file, as a new process would.
func (f *fixture) saved(t *testing.T, key string) *ledger.SendState {
	t.Helper()
	l, err := ledger.Load(f.options.LedgerPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if l.Sends[key] == nil {
		t.Fatalf("no record of %q", key)
	}
	return l.Sends[key]
}

func TestAPlainFailureFromGCDoesNotHideAPostStillToCome(t *testing.T) {
	for _, where := range []string{"the create is with Google", "the callback waits for its turn", "Google took it and the answer was lost"} {
		t.Run(where, func(t *testing.T) {
			f := setup(t)
			callback, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			creating, goOn := make(chan struct{}), make(chan struct{})
			before, giveUp, create := func() {}, func(<-chan struct{}) {}, postThen(func() {})
			switch where {
			case "the create is with Google":
				create = func(r *http.Request) (*http.Response, error) {
					close(creating)
					<-goOn
					return postThen(func() {})(r)
				}
				giveUp = func(<-chan struct{}) { <-creating }
			case "the callback waits for its turn":
				before = func() {
					unlock, err := f.s.lock(t.Context(), "send:late")
					if err != nil {
						t.Error(err)
						return
					}
					go func() { <-goOn; unlock() }()
				}
			case "Google took it and the answer was lost":
				create = func(r *http.Request) (*http.Response, error) {
					if _, err := postThen(hangUp)(r); err != nil {
						return nil, err
					}
					return nil, io.ErrUnexpectedEOF
				}
				giveUp = func(ended <-chan struct{}) { <-ended }
			}
			gc, ended := f.deafGC(t, callback, before, giveUp)
			f.s.SetClients(f.creating(t, create), gc)
			f.wantUnknown(t, "gc gave up", f.try(t, t.Context(), command("late")))
			close(goOn)
			<-ended
			if f.count() != 1 {
				t.Fatalf("the message did not land: messages=%d", f.count())
			}
			f.s.SetClients(f.options.Chat, f.options.GC)
			f.gc.Bind(conversation("spaces/room"), "session")
			if got := f.try(t, t.Context(), command("late")); !got.Delivered || !got.Recorded || f.count() != 1 {
				t.Fatalf("second try: %+v, messages=%d", got, f.count())
			}
			if f.saved(t, "late").Open {
				t.Error("a delivered send is still open")
			}
		})
	}
}

// The mark is on disk before the create leaves, so a crash cannot lose it. Only
// Google's refusal of a send that no earlier try left open takes it off again.
func TestASendIsOpenFromItsCreateToItsProof(t *testing.T) {
	refuse := func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
	}
	lose := func(hangUp func()) func(*http.Request) (*http.Response, error) {
		return func(*http.Request) (*http.Response, error) { hangUp(); return nil, io.ErrUnexpectedEOF }
	}
	for _, row := range []struct {
		name       string
		openBefore bool
		create     func(*http.Request) (*http.Response, error)
		kind       string
		open       bool
	}{
		{"refused", false, refuse, "auth", false},
		{"refused after an unknown try", true, refuse, "unknown", true},
		{"delivered", false, postThen(func() {}), "", false},
		{"delivered after an unknown try", true, postThen(func() {}), "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setup(t)
			if row.openBefore {
				ctx, hangUp := context.WithCancel(t.Context())
				defer hangUp()
				f.s.SetClients(f.creating(t, lose(hangUp)), f.options.GC)
				f.wantUnknown(t, "the try before", f.try(t, ctx, command("mark")))
			}
			creates := 0
			f.s.SetClients(f.creating(t, func(r *http.Request) (*http.Response, error) {
				creates++
				if !f.saved(t, "mark").Open {
					t.Error("a create left before the mark was saved")
				}
				return row.create(r)
			}), f.options.GC)
			got := f.try(t, t.Context(), command("mark"))
			if creates != 1 || got.Delivered != (row.kind == "") || got.FailureKind != row.kind {
				t.Errorf("%+v, creates=%d; want kind %q", got, creates, row.kind)
			}
			if v := f.saved(t, "mark"); v.Open != row.open {
				t.Errorf("open=%v, want %v: %+v", v.Open, row.open, v)
			}
		})
	}
}

// A retry whose --to message cannot be read never reaches the send, but its key
// may already have posted.
func TestAFailedLookupDoesNotHideWhatTheKeyMayHavePosted(t *testing.T) {
	const elsewhere = "spaces/room/messages/elsewhere"
	for _, row := range []struct {
		name, kind string
		before     func(t *testing.T, f *fixture)
	}{
		{"a new key", "transient", func(*testing.T, *fixture) {}},
		{"a key Google refused", "transient", func(t *testing.T, f *fixture) {
			f.s.SetClients(f.creating(t, func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
			}), f.options.GC)
			if got := f.try(t, t.Context(), command("retry")); got.FailureKind != "auth" {
				t.Fatalf("%+v", got)
			}
		}},
		{"an open key", "unknown", func(t *testing.T, f *fixture) {
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			f.s.SetClients(f.creating(t, func(*http.Request) (*http.Response, error) { hangUp(); return nil, io.ErrUnexpectedEOF }), f.options.GC)
			f.wantUnknown(t, "the try before", f.try(t, ctx, command("retry")))
		}},
		{"a delivered key", "unknown", func(t *testing.T, f *fixture) {
			if got := f.try(t, t.Context(), command("retry")); !got.Delivered {
				t.Fatalf("%+v", got)
			}
		}},
		{"a key whose callback is at work", "unknown", func(t *testing.T, f *fixture) {
			unlock, err := f.s.lock(t.Context(), "send:retry")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setup(t)
			row.before(t, f)
			f.s.SetHealth(Health{State: "initializing"})
			cmd := command("retry")
			cmd["to"] = elsewhere
			got := f.try(t, t.Context(), cmd)
			if got.Delivered || got.FailureKind != row.kind || !strings.Contains(got.Reason, "could not read the --to message") {
				t.Errorf("%+v, want kind %q", got, row.kind)
			}
		})
	}
}
