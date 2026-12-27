package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/wire"
)

// A message whose POST gc did not answer can still end in four ways. The
// service of a second account runs each to its end. The mail about it goes to
// the identity's agent and not to the room's own, it says where the whole text
// lies, and its commands name the account: without the name, read asks the first
// account in a room both are in.
func TestEveryEndOfADoubtIsMailedForItsAccount(t *testing.T) {
	const id, seat, session = "spaces/room/messages/lost", "front-desk", "example-session"
	notTaken := fakegc.PostStep{Drop: true, HTTPStatus: 500}
	queued := wire.Delivery{Status: "pending", ExpectedBytes: 120, Members: []wire.DeliveryMember{{SessionID: session, Status: "pending", ExpectedBytes: 120}}}
	held := wire.Delivery{Status: "pending", Terminal: true, ExpectedBytes: 120, Members: []wire.DeliveryMember{{SessionID: session, Status: "pending", ExpectedBytes: 120, Terminal: true}}}
	type run struct {
		*testing.T
		gc     *fakegc.Server
		change func() *ledger.ChangeState
		pass   func(time.Duration)
	}
	// concluded waits for the receipt of a copy after the last one and ends it.
	concluded := func(r run, after string, d wire.Delivery) string {
		r.Helper()
		var receipt string
		waitFor(r.T, 10*time.Second, func() bool {
			c := r.change()
			if c != nil && c.Status == "pending" {
				receipt = c.ReceiptID
			}
			return receipt != "" && receipt != after
		})
		r.gc.SetReceipt(receipt, wire.ReceiptResponse{State: "concluded", Delivery: d})
		return receipt
	}
	for name, tc := range map[string]struct {
		posts  []fakegc.PostStep
		script []wire.Delivery
		drive  func(run)
		reason string
	}{
		"a day without proof": {
			posts:  slices.Repeat([]fakegc.PostStep{notTaken}, 5000),
			drive:  func(r run) { r.pass(24 * time.Hour) },
			reason: "not delivered within the retry bound",
		},
		"a fragment and four POSTs": {
			posts:  append([]fakegc.PostStep{notTaken, {}}, slices.Repeat([]fakegc.PostStep{{Drop: true}}, 100)...),
			script: slices.Repeat([]wire.Delivery{{Status: "partial"}}, 100),
			drive:  func(run) {},
			reason: "delivery retries exhausted",
		},
		"a hold in the terminal": {
			posts:  []fakegc.PostStep{notTaken},
			script: []wire.Delivery{{Status: "pending"}},
			drive:  func(r run) { concluded(r, "", held) },
			reason: "gc holds the delivery; operator attention",
		},
		"a marked copy queued and never seen": {
			posts:  []fakegc.PostStep{notTaken},
			script: slices.Repeat([]wire.Delivery{{Status: "pending"}}, 2),
			drive: func(r run) {
				last := ""
				for range 2 {
					last = concluded(r, last, queued)
					waitFor(r.T, 10*time.Second, func() bool { c := r.change(); return c != nil && !c.QueuedAt.IsZero() })
					// The session works on for more than an hour without it.
					r.pass(10 * time.Minute)
					r.pass(time.Hour)
				}
			},
			reason: "gc queued the message and the agent's session never showed it",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := deliveryCommands(t)
			var ahead atomic.Int64
			now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
			f := inCity(t, t.TempDir(), "gchat-2", "two")
			f.cfg.Settings.Identities[0].Agent = "support"
			f.gc.Configure(func(s *fakegc.Server) {
				s.Now = now
				s.Seats = map[string]string{"spaces/room": seat}
				s.SessionLogs = map[string][]json.RawMessage{seat: {}, session: {}}
				s.Posts, s.Script = tc.posts, tc.script
			})
			send := f.runDeliveries(t, dir, now)
			change := func() *ledger.ChangeState {
				l, err := ledger.Load(f.cfg.Endpoints.StateFile, true)
				if err != nil {
					return nil
				}
				return l.Changes[id]
			}
			send("lost")
			waitFor(t, 10*time.Second, func() bool { c := change(); return c != nil && !c.UnansweredAt.IsZero() })
			tc.drive(run{t, f.gc, change, func(d time.Duration) {
				ahead.Add(int64(d))
				at, _ := json.Marshal(now().UTC())
				entry := json.RawMessage(fmt.Sprintf(`{"type":"assistant","timestamp":%s,"message":{"role":"assistant","content":[{"type":"text","text":"at work"}]}}`, at))
				f.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[session] = append(s.SessionLogs[session], entry) })
			}})
			var mail string
			waitFor(t, 10*time.Second, func() bool {
				args, _ := os.ReadFile(filepath.Join(dir, "args"))
				for _, m := range strings.Split("\n"+string(args), "\nmail\nsend\n") {
					if strings.Contains(m, "State: unresolved") && strings.Contains(m, "This mail never carries") {
						mail = m
					}
				}
				return mail != ""
			})
			if c := change(); c == nil || c.Status != "unresolved" || c.Reason != tc.reason || c.UnansweredAt.IsZero() {
				t.Fatalf("ended as %+v", c)
			}
			for _, want := range []string{
				"\nsupport\n--dedup\ngchat:examplecity:two:delivery:",
				":ended\n--notify\n",
				"\nReason: " + tc.reason + "\n",
				"\nWhere its text lies: in Google Chat (the read command below), and in the adapter's ledger " + f.cfg.Endpoints.StateFile + " under this delivery ID\n",
				"\nRead the message: gc gchat read --account two --space spaces/room ",
				"\n  gc gchat resolve --account two " + id + " --accept ",
				"\n  gc gchat resolve --account two " + id + " --replay ",
			} {
				if !strings.Contains("\n"+mail, want) {
					t.Errorf("the end mail does not hold %q:\n%s", want, mail)
				}
			}
		})
	}
}
