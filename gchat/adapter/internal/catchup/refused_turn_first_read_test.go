package catchup

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/inbound"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/wire"
	api "google.golang.org/api/chat/v1"
)

// Probe P9 of the Fable read on packs pull request 135, through a real first
// read (gp-e5w3). Two live messages of a room the inventory has not listed
// yet are merged into one turn, and gc refuses it. The first read then finds
// the identity's membership dated at the second message: it installs that
// bound and retires the room's history in the same save, before its queue
// reads a page. The first message is history and is never posted. The second
// is not, and is posted once, under the turn's delivery. At main the turn was
// judged by its first message's time and both were retired.
func TestFirstReadBoundBetweenTheActsOfARefusedTurn(t *testing.T) {
	f := setup(t)
	now := frozen
	window := "8s"
	f.opts.Config.Settings.CoalesceWindow = &window
	l := ledger.New()
	if _, err := InitializeHistoryWithReport(l, f.opts.Config, now.Add(-time.Minute), f.opts.Logger); err != nil {
		t.Fatal(err)
	}
	f.opts.Ledger = l
	opts := inbound.Options{
		Config: f.opts.Config, Ledger: l, LedgerMu: f.opts.LedgerMu, LedgerPath: f.opts.LedgerPath,
		GC: gcclient.New(f.gc.URL(), "examplecity"), Chat: f.opts.Chat, IdentityUserID: "users/123",
		Logger: f.opts.Logger, Now: func() time.Time { return now }, RetryDelay: time.Millisecond,
		Raise: func(context.Context, inbound.Raise) error { return nil },
	}
	p, err := inbound.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	f.opts.Processor, f.opts.Now = p, opts.Now
	f.newRunner(t)
	const space = "spaces/room"
	f.addSpace(space, false)
	var acts []*api.Message
	for i := 1; i <= 2; i++ {
		now = now.Add(time.Second)
		m := f.addMessage(space, i, now)
		m.Text = fmt.Sprintf("body-%03d", i)
		acts = append(acts, m)
		ev := &puller.Event{Changes: []puller.Change{{Kind: "message.created", Space: space, Message: m, EventTime: now, PublishTime: now}}}
		if out, err := p.Handle(t.Context(), ev); err != nil || out != puller.Ack {
			t.Fatalf("live message %d: %v %v", i, out, err)
		}
	}
	f.gc.Configure(func(s *fakegc.Server) {
		s.Script = []wire.Delivery{{Status: "failed"}, {Status: "failed"}, {Status: "failed"}, {Status: "failed"}}
	})
	now = now.Add(9 * time.Second)
	_ = p.Poll(t.Context())
	var owner *ledger.ChangeState
	for _, c := range l.Changes {
		if len(c.Members) > 0 {
			owner = c
		}
	}
	if owner == nil || len(owner.Members) != 2 || owner.Status != "intent" || owner.Attempts != 4 {
		t.Fatalf("the two messages are not one refused turn: %+v", owner)
	}
	refused := len(f.gc.Inbound())
	// The membership is dated at the second message.
	joined, _ := time.Parse(time.RFC3339Nano, acts[1].CreateTime)
	f.google.Memberships[space+"/members/123"] = &api.Membership{Name: space + "/members/123", State: "JOINED", CreateTime: joined.Format(time.RFC3339Nano)}
	if err := f.r.Freeze(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if s := l.Spaces[space]; s == nil || !s.JoinedAt.Equal(joined) {
		t.Fatalf("the first read did not install the membership's bound: %+v", s)
	}
	// The queue reads its pages, and the poll retries the turn.
	for pass := 0; pass < 3; pass++ {
		if _, _, err := f.r.Pass(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		now = now.Add(time.Minute)
		if err := p.Poll(t.Context()); err != nil {
			t.Fatalf("poll %d: %v", pass, err)
		}
	}
	turns := f.gc.Inbound()[refused:]
	var lines []string
	first, second := 0, 0
	for _, w := range turns {
		lines = append(lines, fmt.Sprintf("%s: %q", w.ProviderMessageID, w.Text))
		first += strings.Count(w.Text, acts[0].Text)
		second += strings.Count(w.Text, acts[1].Text)
		if strings.Contains(w.Text, acts[1].Text) && w.ProviderMessageID != owner.ID {
			t.Errorf("the second message was posted under %s, not the turn's delivery %s", w.ProviderMessageID, owner.ID)
		}
	}
	if first != 0 || second != 1 {
		t.Errorf("after the first read: %q posted %d times (want 0), %q %d times (want 1): %v", acts[0].Text, first, acts[1].Text, second, lines)
	}
}
