package inbound

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakedoor"
	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/principal"
	"gchat-adapter/internal/wire"
)

// coldLookup is a directory a new process asks with nothing cached: until
// answer is set, a lookup waits for its context to end and says so on asked.
type coldLookup struct {
	asked  chan string
	answer atomic.Bool
}

func (d *coldLookup) lookup(ctx context.Context, id string) (string, error) {
	if d.answer.Load() {
		return strings.TrimPrefix(id, "users/") + "@example.com", nil
	}
	select {
	case d.asked <- id:
	default:
	}
	<-ctx.Done()
	return "", ctx.Err()
}

// coldPrincipals is a resolver over the root copy in dir whose directory
// cache is empty, as after a restart.
func coldPrincipals(dir string) (*principal.Resolver, *coldLookup) {
	d := &coldLookup{asked: make(chan string, 1)}
	book := owners.ForTest(owners.TestOptions{Dir: dir, IsRoot: fakedoor.Root, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: fakedoor.Wait})
	return principal.New(principal.Options{Book: book, Lookup: d.lookup}), d
}

// TestChatOwnerCancelledLookupKeepsTheTurn: a recovery pass asks the
// directory who a stored frame's sender is now before it posts the turn. A
// pass cancelled during that wait (a shutdown) has sent nothing, so it
// leaves the turn waiting as it found it, and the next pass sends it and it
// lands. Two turns a recovery pass posts: an operator's replay of a turn gc
// refused before it claimed it, and a retry after four "not delivered"
// answers.
func TestChatOwnerCancelledLookupKeepsTheTurn(t *testing.T) {
	for _, row := range []struct {
		name string
		// ready leaves one owner-framed turn of message() waiting for a
		// recovery pass and returns the posts gc has had by then.
		ready func(t *testing.T, rf *retryFixture) int
	}{
		{"an operator's replay", func(t *testing.T, rf *retryFixture) int {
			// gc refuses the first POST before it claims the message, so
			// the turn is unresolved and gc holds no delivery of it.
			rf.gc.Configure(func(s *fakegc.Server) { s.Posts = []fakegc.PostStep{{HTTPStatus: 400}} })
			m := message()
			m.CreateTime = retryStart.Format(time.RFC3339Nano)
			handle(t, rf.fixture, event("c1", "message.created", m))
			replay(t, rf, messageName)
			return 1
		}},
		{"a retry after four not delivered", func(t *testing.T, rf *retryFixture) int {
			rf.script(repeat(firstPOSTs, failedWith("not delivered"), wire.Delivery{Status: "delivered"})...)
			m := message()
			m.CreateTime = retryStart.Format(time.RFC3339Nano)
			handle(t, rf.fixture, event("c1", "message.created", m))
			rf.clock.Set(rf.change(t, messageName).NextAttempt)
			return firstPOSTs
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var dir string
			rf := retrySetup(t, func(o *Options) { o.Principals, dir = rootPrincipals(t, framedOwner) })
			posts := row.ready(t, rf)
			if got := rf.gc.Inbound(); len(got) != posts || !saysOwner(got[0]) {
				t.Fatalf("before the pass: posts=%d, want %d framed as an owner's", len(got), posts)
			}
			before := rf.change(t, messageName)
			if before.Status != "intent" {
				t.Fatalf("before the pass the turn is %s, not waiting", before.Status)
			}
			cold, directory := coldPrincipals(dir)
			rf.p.opts.Principals = cold

			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				select {
				case <-directory.asked:
					cancel()
				case <-ctx.Done():
				}
			}()
			err := rf.p.Poll(ctx)
			cancel()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the pass did not end with its cancellation: %v", err)
			}

			if got := len(rf.gc.Inbound()); got != posts {
				t.Fatalf("the cancelled pass reached gc: posts=%d, want %d", got, posts)
			}
			rf.opts.LedgerMu.Lock()
			lost := rf.l.Unresolved[messageName]
			rf.opts.LedgerMu.Unlock()
			if lost != nil {
				t.Fatalf("the cancelled pass ended a turn gc never received: %s %q", lost.Status, lost.Reason)
			}
			after := rf.change(t, messageName)
			if after.Status != "intent" || after.Attempts != before.Attempts || after.Reason != before.Reason {
				t.Fatalf("the cancelled pass changed the waiting turn: %s attempts %d reason %q, was attempts %d reason %q",
					after.Status, after.Attempts, after.Reason, before.Attempts, before.Reason)
			}

			// The next pass need not ask the directory at all (the resolver
			// keeps a failed lookup for a while). The owner label holds
			// because root's copy names the owner by Chat id.
			directory.answer.Store(true)
			rf.poll(t)
			got := rf.gc.Inbound()
			if len(got) != posts+1 || got[posts].ProviderMessageID != messageName {
				t.Fatalf("the next pass did not send the turn: posts=%d, want %d", len(got), posts+1)
			}
			if !saysOwner(got[posts]) {
				t.Fatalf("the owner's turn lost its label: %q", got[posts].Text)
			}
			if c := rf.change(t, messageName); c.Status != "committed" || c.Reason != "delivered" {
				t.Fatalf("the sent turn did not land: %s %q", c.Status, c.Reason)
			}
		})
	}
}
