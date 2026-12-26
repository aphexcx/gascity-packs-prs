package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// A line that a session took and answered is settled. When the session hands off
// after that, the next conversation has a transcript of its own without the line,
// and the adapter must not take that for a loss: no dead letter, no mail and no
// second copy, whatever limit passes, and also when the adapter starts anew and
// has only its records (gp-4tgec).
//
// Two pieces of code settle a person's line. A company room, a direct message to
// an agent's own app and a group message share the first one, below. A direct
// message to the switchboard app and a bound room take gc's inbound road, where
// the hold loop and the observer of ingested lines do it.

const answeredLine = "please order twelve more"

func TestLineAnsweredBeforeAHandoffStaysSettled(t *testing.T) {
	for _, s := range personSurfaces {
		for _, queued := range []bool{false, true} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/queued=%t/restart=%t", s.name, queued, restart), func(t *testing.T) {
					gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
					h := openPersonSurface(t, s, gc, srv.URL)
					h.looks, h.gw.assumeRead = true, false
					mails, acks := &noticeSpy{}, &ackSpy{}
					h.watchNotices(mails, acks)
					h.gw.reactHookTok = func(_, method, channel, ts, name string) ackOutcome { return acks.react(method, channel, ts, name) }

					// 1. The session takes the line and answers it.
					if queued {
						gc.typedAway(1)
					}
					h.sayOn(t, s, answeredLine)
					if queued {
						h.sweepAfter(30 * time.Second)
						h.sweepAfter(30 * time.Second)
						gc.readQueue(h.now())
						gc.set(func() { gc.working = false })
					}
					h.sweepAfter(30 * time.Second)

					// 2. It hands off.
					h.advance(time.Second)
					gc.handoff(h.now())
					if restart {
						h.startAgain(t, srv.URL)
					}

					// 3. Every limit passes: five and ten minutes, and a day.
					for i := 0; i < 45; i++ {
						h.sweepAfter(time.Minute)
					}
					for i := 0; i < 13; i++ {
						h.sweepAfter(2 * time.Hour)
					}

					// 4. The line is where it was.
					receipts, err := h.receipts.List()
					if err != nil || len(receipts) != 1 {
						t.Fatalf("%d receipts, err=%v, want one", len(receipts), err)
					}
					if got := receipts[0].Status; got != ingressStatusDelivered {
						t.Errorf("on record as %q, want delivered", got)
					}
					if posts, _ := gc.counts(); posts != 1 {
						t.Errorf("posted %d times, want once: the next conversation was given a line that is answered", posts)
					}
					if sent := mails.all(); len(sent) != 0 {
						t.Errorf("%d mail(s) about it, want none: %s", len(sent), sent[0].Subject)
					}
					if got := signs(acks); len(got) != 0 {
						t.Errorf("warning signs = %v, want none", got)
					}
				})
			}
		}
	}
}

// answeredRig is one adapter on gc's inbound road, against a seat whose
// conversations change. start builds it from what is on disk.
type answeredRig struct {
	t                *testing.T
	now              time.Time
	dir, url         string
	city             *fakeHandoffCity
	cfg              config
	o                *ingestionObserver
	lost, unseen     int
	channel, ts, why string
	projects         string // where an ended conversation is kept; "" keeps none
}

// handOff ends the seat's conversation and starts the next one.
func (rig *answeredRig) handOff(before, after string) {
	rig.t.Helper()
	if rig.projects != "" {
		var entries []map[string]any
		for _, raw := range rig.city.transcripts[before] {
			var e map[string]any
			if err := json.Unmarshal(raw, &e); err != nil {
				rig.t.Fatal(err)
			}
			entries = append(entries, e)
		}
		keepConversation(rig.projects, entries)
	}
	rig.city.setActiveConv(after)
	rig.city.appendEntry(after, fakeUserEntry(after, "next", rig.now.Add(time.Second), "the next conversation's first prompt"))
	rig.city.appendEntry(after, fakeAssistantEntry(after, "next-answer", rig.now.Add(2*time.Second), "end_turn"))
}

func (rig *answeredRig) start(again bool) {
	rig.t.Helper()
	cfg := recoveryTestConfig(rig.t, rig.url)
	cfg.cityPath, cfg.inboundDeadLetterDir, cfg.claudeProjectsDir = rig.dir, filepath.Join(rig.dir, "dead"), rig.projects
	cfg.inboundJournal = &inboundJournal{dir: filepath.Join(rig.dir, "journal"), now: func() time.Time { return rig.now }}
	cfg.deadLetterAlerts = newDeadLetterAlerts(rig.dir)
	cfg.deadLetterAlerts.send = func(_, body string) (operatorMailReceipt, error) {
		rig.lost, rig.why = rig.lost+1, body
		return operatorMailReceipt{ID: "mail", Notified: true}, nil
	}
	if err := installInboundRecovery(&cfg); err != nil {
		rig.t.Fatal(err)
	}
	cfg.inboundRecovery.now = func() time.Time { return rig.now }
	delivering := cfg
	cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
		return deliverCoalescedBatch(delivering, channel, batch)
	}
	rig.cfg = cfg
	rig.o = &ingestionObserver{cfg: cfg, now: func() time.Time { return rig.now },
		notify: func(context.Context, []inboundJournalRecord) error { rig.unseen++; return nil }}
	rig.o.fetch = rig.o.fetchTranscript
	if again {
		cfg.inboundRecovery.tick(true)
	}
}

// pass runs the hold loop and the observer once every step, for d.
func (rig *answeredRig) pass(d, step time.Duration) {
	rig.t.Helper()
	for end := rig.now.Add(d); rig.now.Before(end); {
		rig.now = rig.now.Add(step)
		rig.cfg.inboundRecovery.tick(false)
		if err := rig.o.step(context.Background()); err != nil {
			rig.t.Fatal(err)
		}
		rig.cfg.deadLetterAlerts.wait()
	}
}

func TestInboundLineAnsweredBeforeAHandoffStaysSettled(t *testing.T) {
	const seat, before, after = "session-of-the-seat", "conversation-before", "conversation-after"
	member := func(id, fields string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"%s}]}`, id, seat, fields)
	}
	for name, delivery := range map[string]string{
		"typed at once":       "", // the fake's own answer: delivered
		"queued by gc":        member("ir-queued", `,"delivered_bytes":0,"expected_bytes":120,"error":"queued for the replacement session; do not resend"`),
		"its end not known":   member("ir-pending", ""),
		"counted, unfinished": member("ir-landed", `,"delivered_bytes":120,"expected_bytes":120`),
	} {
		for _, channel := range []string{"DTEST01", "CTEST01"} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restart=%t", name, channel, restart), func(t *testing.T) {
					rig := &answeredRig{t: t, dir: t.TempDir(), channel: channel, ts: "1767348000.000100"}
					rig.now = time.Date(2026, 1, 2, 10, 0, 1, 0, time.UTC)
					rig.city = newFakeHandoffCity(seat, before, func() time.Time { return rig.now })
					if delivery != "" {
						var id struct {
							ReceiptID string `json:"receipt_id"`
						}
						if err := json.Unmarshal([]byte(delivery), &id); err != nil {
							t.Fatal(err)
						}
						rig.city.inboundReceipts[rig.ts] = `{"delivery":` + delivery + `}`
						rig.city.pollResponses[id.ReceiptID] = fmt.Sprintf(`{"receipt_id":%q,"state":"concluded","delivery":%s}`, id.ReceiptID, delivery)
					}
					srv := httptest.NewServer(rig.city.handler())
					t.Cleanup(srv.Close)
					rig.url = srv.URL
					rig.city.appendEntry(before, fakeUserEntry(before, "first", rig.now.Add(-time.Hour), "the first prompt"))
					rig.city.appendEntry(before, fakeAssistantEntry(before, "first-answer", rig.now.Add(-time.Hour), "end_turn"))
					rig.start(false)

					// 1. The session takes the line and answers it. Only its transcript
					// says so: a reply outside a thread is no proof in the journal.
					rig.cfg.coalescer.enqueue(channel, examplePending(channel, rig.ts, answeredLine))
					rig.cfg.coalescer.flushAheadOf(channel, "")
					if len(rig.city.extmsgPosts) != 1 {
						t.Fatalf("posted %d times, want once", len(rig.city.extmsgPosts))
					}
					text := rig.city.extmsgPosts[0].Text
					rig.pass(20*time.Second, 5*time.Second)
					if name == "queued by gc" {
						rig.city.appendEntry(before, fakeDeferredHookSuccess(before, "taken", rig.now, channel, "Example Person", text, rig.ts, ""))
					} else {
						rig.city.appendEntry(before, fakeUserEntry(before, "taken", rig.now, fakeExtmsgReminder(channel, "Example Person", text, rig.ts, "")))
					}
					rig.city.appendEntry(before, fakeAssistantEntry(before, "answer", rig.now.Add(time.Second), "end_turn"))
					rig.pass(10*time.Second, 5*time.Second)

					// 2. It hands off.
					for _, e := range fakeHandoffRequestEntries(before, rig.now) {
						rig.city.appendEntry(before, e)
					}
					rig.city.appendEntry(before, fakeCostStateExit(before))
					rig.handOff(before, after)
					if restart {
						rig.start(true)
					}

					// 3. Every limit passes: three and thirty minutes, the hold loop's
					// backstop at forty, and the two hours of a late proof.
					rig.pass(4*time.Minute, 10*time.Second)
					rig.pass(45*time.Minute, time.Minute)
					rig.pass(100*time.Minute, 20*time.Minute)

					// 4. The line is where it was.
					if rig.lost != 0 || rig.unseen != 0 {
						t.Errorf("%d loss mail(s) and %d unseen mail(s), want none: %s", rig.lost, rig.unseen, rig.why)
					}
					if n := deadLetterRowsFor(t, rig.cfg.inboundDeadLetterDir, rig.ts); n != 0 {
						t.Errorf("%d dead letter(s), want none", n)
					}
					if again := len(rig.city.extmsgPosts) - 1 + len(rig.city.sessionDirectPosts); again != 0 {
						t.Errorf("posted again %d time(s): the next conversation was given a line that is answered", again)
					}
					// The observer settles a line in the journal, the hold loop its own.
					_, seen := journalHasStatus(t, rig.cfg.inboundJournal, channel, rig.ts, "ingested")
					if held := rig.cfg.inboundRecovery.state.Entries[originKey(channel, rig.ts)]; !seen && held.DeliveredAt.IsZero() {
						t.Errorf("neither record says that the session took the line: %+v", held)
					}
					if c := rig.cfg.inboundRecovery.counts()[channel]; c != (inboundRecoveryCounts{}) {
						t.Errorf("the hold loop still counts it: %+v", c)
					}
				})
			}
		}
	}
}
