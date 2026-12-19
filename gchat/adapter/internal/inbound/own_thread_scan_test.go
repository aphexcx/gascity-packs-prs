package inbound

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/ack"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/ledger"
	api "google.golang.org/api/chat/v1"
)

// gp-5qjn C: a fresh arrival scans the ledger for the identity's earlier
// post in its thread only where the answer can count for the
// acknowledgement: a message with no tag of the identity, outside a DM. A
// room set to all still scans on arrival: the acknowledgement reads the
// room's setting after the scan, so a room switched to mentions in between
// still has its answer. The wake gate scans where it did: last, and only in
// a room set to mentions for a message with no tag. Every row is delivered
// once and acknowledged as at main.
func TestArrivalScansOwnThreadOnlyWhereItCounts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wake      config.WakePolicy
		kind      string // the message's space type, or ledger:<kind> for a space the ledger knows
		tagged    bool
		scans     int32 // on arrival and at the wake gate together
		addressed bool
	}{
		{"dm", config.WakeMentions, "DIRECT_MESSAGE", false, 0, true},
		{"dm_with_the_default_all", config.WakeAll, "DIRECT_MESSAGE", false, 0, true},
		{"tagged", config.WakeMentions, "SPACE", true, 0, true},
		{"tagged_in_a_room_set_to_all", config.WakeAll, "SPACE", true, 0, true},
		{"untagged_in_a_room_set_to_mentions", config.WakeMentions, "SPACE", false, 2, true},
		{"untagged_in_a_room_set_to_all", config.WakeAll, "SPACE", false, 1, false},
		// The kind as resolveSpace gives it: the ledger's, else the event's.
		{"ledger_dm_event_untyped", config.WakeMentions, "ledger:dm", false, 0, true},
		{"ledger_room_event_dm", config.WakeMentions, "ledger:room", false, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.opts.Config.Settings.Defaults.Wake = tc.wake
			arrived := make(chan ack.Input, 1)
			// The scope that observes every arrival, so each row is acknowledged.
			choice, err := ack.New(ack.Options{Mode: "eyes", Scope: "all", Catalog: ack.Catalog})
			if err != nil {
				t.Fatal(err)
			}
			service := &ack.Service{Choice: choice, Dir: t.TempDir(), Send: func(_ context.Context, in ack.Input, _ ack.Row) error { arrived <- in; return nil }}
			defer service.Wait()
			f.opts.Ack = service
			if f.p, err = New(f.opts); err != nil {
				t.Fatal(err)
			}
			var scans atomic.Int32
			f.p.ownThreadScan = func(l *ledger.Ledger, m *api.Message) bool {
				scans.Add(1)
				return ownThreadReply(l, m)
			}
			now := time.Now().UTC()
			for i := 0; i < 50; i++ {
				postAsSent(f.l, fmt.Sprintf("%s/messages/mayor-post-%02d", space, i), space+"/threads/other", now.Add(-time.Hour))
			}
			postAsSent(f.l, mayorPost, ownThread, now.Add(-time.Minute))
			m := message()
			m.CreateTime = now.Format(time.RFC3339Nano)
			m.Space.SpaceType = tc.kind
			switch tc.kind {
			case "ledger:dm":
				// The ledger knows the space as a DM; the event gives no type.
				f.l.Spaces[space] = &ledger.SpaceState{Kind: "dm"}
				m.Space.SpaceType = ""
			case "ledger:room":
				// The ledger's kind wins over the event's.
				f.l.Spaces[space] = &ledger.SpaceState{Kind: "room"}
				m.Space.SpaceType = "DIRECT_MESSAGE"
			}
			if tc.tagged {
				tagIdentity(m)
			}
			handle(t, f, event("reply", "message.created", m))
			select {
			case in := <-arrived:
				if in.Message != m.Name || in.Addressed != tc.addressed {
					t.Fatalf("acknowledged: %+v, want addressed %v", in, tc.addressed)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the message was not acknowledged")
			}
			if n := len(f.gc.Inbound()); n != 1 {
				t.Fatalf("turns=%d, want 1", n)
			}
			if n := scans.Load(); n != tc.scans {
				t.Fatalf("scans=%d, want %d", n, tc.scans)
			}
		})
	}
}
