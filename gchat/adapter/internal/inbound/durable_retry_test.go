package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/wire"
)

func TestSlowPOSTSurvivesRestartAndReportsRecovery(t *testing.T) {
	rf := retrySetup(t)
	type attempt struct{ key, text string }
	posts := make(chan attempt, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env wire.InboundEnvelope
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Error(err)
			return
		}
		key := r.Header.Get("X-GChat-Message-Key")
		l, err := ledger.Load(rf.opts.LedgerPath, true)
		if err != nil || l.Changes[messageName] == nil || l.Changes[messageName].Attempts == 0 {
			t.Errorf("POST before durable intent: %v", err)
		}
		posts <- attempt{key, env.Message.Text}
		if len(posts) == 1 {
			// Hold the first response beyond the caller's POST deadline.
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		fmt.Fprint(w, `{"delivery":{"status":"delivered"}}`)
	}))
	defer server.Close()
	rf.opts.GC = gcclient.New(server.URL, "examplecity")
	rf.rebuild(t)
	// Include headroom for the durable writes before the client starts.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, _ = rf.p.Handle(ctx, event("slow", "message.created", message()))
	if len(posts) != 1 || ctx.Err() != context.DeadlineExceeded {
		t.Fatalf("first request did not time out, posts=%d err=%v", len(posts), ctx.Err())
	}
	rf.restart(t)
	rf.clock.Add(2*time.Minute + time.Second)
	rf.p.RaiseDue(context.Background())
	rf.p.RaiseDue(context.Background())
	mails := rf.raises.list()
	if c := rf.change(t, messageName); c.Status != "intent" || len(mails) != 1 || mails[0].Ended {
		t.Fatalf("after lost answer: status=%s reason=%s mail=%v", c.Status, c.Reason, mails)
	}
	rf.clock.Add(25 * time.Hour)
	rf.poll(t)
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if c := rf.change(t, messageName); c.Reason != "delivered" || len(posts) != 2 {
		t.Fatalf("recovery: reason=%s attempts=%d", c.Reason, len(posts))
	}
	first, next := <-posts, <-posts
	if first.key == "" || first.key != next.key || strings.Contains(first.text, "may be a repeat") ||
		strings.Count(next.text, "may be a repeat") != 1 || !strings.Contains(next.text, message().CreateTime) {
		t.Fatalf("first=%+v next=%+v", first, next)
	}
	mails = rf.raises.list()
	if len(mails) != 2 || !mails[1].Ended || !strings.Contains(mails[1].Body, "landed") || mails[0].DedupKey() == mails[1].DedupKey() {
		t.Fatalf("waiting and recovery mails: %+v", mails)
	}
}

func TestMessageKeyIsDurableBeforeEveryPOST(t *testing.T) {
	rf := retrySetup(t)
	seen := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env wire.InboundEnvelope
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Error(err)
			return
		}
		id := env.Message.ProviderMessageID
		l, err := ledger.Load(rf.opts.LedgerPath, true)
		if err != nil || l.Changes[id] == nil {
			t.Errorf("missing pending message: %v", err)
			return
		}
		c := l.Changes[id]
		key := r.Header.Get("X-GChat-Message-Key")
		if key == "" || c.MessageKey != key || key != sourceKey(space, id) || c.SourceTime.IsZero() || c.Status != "intent" {
			t.Error("request did not match durable source identity")
		}
		seen <- key
		if len(seen) == 1 {
			fmt.Fprint(w, `{"delivery":{"status":"failed"}}`)
			return
		}
		fmt.Fprint(w, `{"delivery":{"status":"delivered"}}`)
	}))
	defer server.Close()
	rf.opts.GC = gcclient.New(server.URL, "examplecity")
	rf.rebuild(t)
	handle(t, rf.fixture, event("first", "message.created", message()))
	handle(t, rf.fixture, event("other", "message.created", secondMessage()))
	if len(seen) != 3 {
		t.Fatalf("got %d POSTs, want three", len(seen))
	}
	first, retry, other := <-seen, <-seen, <-seen
	if first != retry || first == other || first == sourceKey(otherSpace, messageName) {
		t.Fatal("message key must be stable and scoped to one source change")
	}
}
