package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// company_quick_reply_test.go: a person answers a bot's post without a tag, and the
// adapter has not decided that post yet. The answer waits for it, and not for ever.
// All of it runs on a test clock.

// slowAuthors is Slack telling whose bot wrote a post, after a while.
type slowAuthors struct {
	companyAuthorResolver
	took time.Duration
}

func (s slowAuthors) Resolve(botID string) (companyBotInfo, botResolveOutcome) {
	time.Sleep(s.took)
	return s.companyAuthorResolver.Resolve(botID)
}

// refusingAuthors is Slack refusing, after a while, to show any bot.
type refusingAuthors struct{ took time.Duration }

func (s refusingAuthors) Resolve(string) (companyBotInfo, botResolveOutcome) {
	time.Sleep(s.took)
	return companyBotInfo{}, botResolveRefused
}

// admitAndGoOn takes a message in and lets a second pass.
func (h *companyHarness) admitAndGoOn(t *testing.T, ev slackMessageEvent) {
	t.Helper()
	admitCompanyRoomMessage(t, h, ev)
	time.Sleep(time.Second)
	synctest.Wait()
}

// sweeps runs n sweeps, each to its end.
func (h *companyHarness) sweeps(n int) {
	h.wait()
	for range n {
		h.gw.sweepOnce()
		h.wait()
	}
}

func replyIn(root, ts, text string) slackMessageEvent {
	ev := humanMessage(ts, text)
	ev.ThreadTS = root
	return ev
}

func readersOf(withAmbient bool, more ...string) []string {
	if withAmbient {
		more = append([]string{"ollie " + wakeKindAmbient}, more...)
	}
	return more
}

// An agent that the roster lacks has written the post that a person answers. The
// answer reaches it once, wherever the adapter stands with the post.
func TestQuickReplyWaitsForThePostAboveIt(t *testing.T) {
	const (
		elsewhere = "1700000000.120000"
		root      = "1700000001.120000"
		post      = "1700000002.120000"
		reply     = "1700000003.120000"
	)
	for _, withAmbient := range []bool{false, true} {
		name := "nobody else reads"
		if withAmbient {
			name = "a configured reader"
		}
		want := readersOf(withAmbient, "riley "+wakeKindThreadAmbient)
		for _, tc := range []struct {
			name   string
			places int
			write  func(t *testing.T, h *companyHarness, connect func())
		}{
			{name: "the post has had no worker", places: 1, write: func(t *testing.T, h *companyHarness, _ func()) {
				h.admitAndGoOn(t, rileyThreadPost(elsewhere, "", "I look at the other thing"))
				h.admitAndGoOn(t, rileyThreadPost(post, root, "on it"))
				time.Sleep(time.Second)
				synctest.Wait()
				admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
			}},
			{name: "its author is being looked up", places: 4, write: func(t *testing.T, h *companyHarness, _ func()) {
				h.admitAndGoOn(t, rileyThreadPost(post, root, "on it"))
				admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
			}},
			{name: "the post begins the thread", places: 4, write: func(t *testing.T, h *companyHarness, _ func()) {
				h.admitAndGoOn(t, rileyThreadPost(root, "", "shall I?"))
				admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
			}},
			{name: "both are left from before a start", places: 4, write: func(t *testing.T, h *companyHarness, connect func()) {
				for range cap(h.gw.cfg.dispatchSem) {
					h.gw.cfg.dispatchSem <- struct{}{}
				}
				h.admitAndGoOn(t, rileyThreadPost(post, root, "on it"))
				h.admitAndGoOn(t, replyIn(root, reply, "any update?"))
				connect()
				if err := h.gw.recoverPending(); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				gc := newFakeGC(t)
				synctest.Test(t, func(t *testing.T) {
					h, authenticate := unlistedRileyHarness(t, gc.server.URL, withAmbient)
					connect := func() {
						h.reopen(t, gc.server.URL, tc.places)
						authenticate()
						h.useInProcess(gc)
						h.gw.authors = slowAuthors{h.gw.authors, 2 * time.Second}
						h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
							time.Sleep(10 * time.Second)
							return map[string]bool{botRiley: true}, true
						}
					}
					connect()
					tc.write(t, h, connect)
					time.Sleep(time.Second)
					synctest.Wait()
					if got, r := h.turns(t, reply); isTerminalStatus(r.Status) || len(got) > 0 || len(r.Targets) > 0 {
						t.Errorf("the reply is decided before the post above it: %s %s %v", r.Status, r.Reason, got)
					}
					if held := len(h.gw.cfg.dispatchSem) + len(h.gw.lookPlaces); held > 1 {
						t.Errorf("%d places are held, want the post's alone", held)
					}
					h.sweeps(2)
					if got, r := h.turns(t, reply); !slices.Equal(got, want) {
						t.Errorf("turns of the reply = %v (%s %s), want %v", got, r.Status, r.Reason, want)
					}
					calls := len(gc.sessionCalls())
					h.sweeps(1)
					if after := len(gc.sessionCalls()); calls != len(want) || after != calls {
						t.Errorf("%d session calls, and %d after one more sweep, want %d", calls, after, len(want))
					}
				})
			})
		}
	}
}

// The post stays undecided, because Slack does not say whose bot wrote it. The reply
// waits for as many passes as companyPostWaitPasses says, and then it is decided
// without the post.
func TestWaitForThePostAboveEnds(t *testing.T) {
	const (
		root  = "1700000001.130000"
		post  = "1700000002.130000"
		reply = "1700000003.130000"
	)
	for _, withAmbient := range []bool{false, true} {
		name, status := "nobody else reads", ingressStatusNoDelivery
		if withAmbient {
			name, status = "a configured reader", ingressStatusDelivered
		}
		t.Run(name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, connect := unlistedRileyHarness(t, gc.server.URL, withAmbient)
				connect()
				h.useInProcess(gc)
				h.gw.authors = fakeAuthorResolver{transient: map[string]bool{"B0RILEY": true}}
				h.admitAndGoOn(t, rileyThreadPost(post, root, "on it"))
				admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
				h.wait()
				for pass := 1; pass <= companyPostWaitPasses; pass++ {
					_, r := h.turns(t, reply)
					if r.Status != ingressStatusReceived || r.Reason != companyReasonPostAbove || r.RecoveryAttempts != pass {
						t.Fatalf("after pass %d the reply stands at %s %q, pass %d", pass, r.Status, r.Reason, r.RecoveryAttempts)
					}
					h.sweeps(1)
				}
				got, r := h.turns(t, reply)
				if !slices.Equal(got, readersOf(withAmbient)) || r.Status != status {
					t.Errorf("at the end of the wait: turns = %v (%s %s), want %v (%s)", got, r.Status, r.Reason, readersOf(withAmbient), status)
				}
			})
		})
	}
}

// rileyResult is a post of riley's that brings the result of a task.
func rileyResult(ts, root string) slackMessageEvent {
	ev := rileyThreadPost(ts, root, "done")
	ev.Metadata = resultMetadata("gcs-0123456789abcdef0123", root)
	return ev
}

// There is one place for all work, and at every sweep something else has it: a post
// whose bot Slack refuses to show each time. The wait of a reply ends all the same, and
// the room's configured reader gets it, once.
func TestWaitEndsAlsoWithoutAPlace(t *testing.T) {
	const (
		elsewhere = "1700000000.131000"
		root      = "1700000001.131000"
		post      = "1700000002.131000"
		reply     = "1700000003.131000"
	)
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, h *companyHarness)
	}{
		{name: "the post above has it", write: func(t *testing.T, h *companyHarness) {
			admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
			h.wait() // the first refusal
			admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
		}},
		{name: "the replay chain of the post above has it", write: func(t *testing.T, h *companyHarness) {
			admitCompanyRoomMessage(t, h, rileyResult(post, root))
			h.wait()
			admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
		}},
		{name: "a post in another thread has it", write: func(t *testing.T, h *companyHarness) {
			admitCompanyRoomMessage(t, h, rileyThreadPost(elsewhere, "", "I look at the other thing"))
			h.wait()
			admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
			h.wait()
			admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, _ := onePlaceHarness(t, gc, true)
				h.gw.authors = refusingAuthors{time.Second}
				tc.write(t, h)
				h.wait()
				ended := 0
				for sweep := 1; sweep <= 10; sweep++ {
					h.sweeps(1)
					if _, r := h.turns(t, reply); ended == 0 && isTerminalStatus(r.Status) {
						ended = sweep
					}
				}
				got, r := h.turns(t, reply)
				if !slices.Equal(got, readersOf(true)) || len(gc.sessionCalls()) != 1 {
					t.Errorf("after ten sweeps: turns = %v (%s %s) by %d calls, want %v by one", got, r.Status, r.Reason, len(gc.sessionCalls()), readersOf(true))
				}
				if ended == 0 || ended > companyPostWaitPasses+1 {
					t.Errorf("the wait ended with sweep %d, want one of the first %d", ended, companyPostWaitPasses+1)
				}
			})
		})
	}
}

// Nothing in the thread found a place for longer than a reply waits. The post above the
// reply is then decided first, so that its author gets the reply too.
func TestPostIsTriedBeforeAReplyWhoseWaitIsOver(t *testing.T) {
	const (
		root  = "1700000001.132000"
		post  = "1700000002.132000"
		reply = "1700000003.132000"
	)
	for name, above := range map[string]slackMessageEvent{"a post": rileyThreadPost(post, root, "on it"), "a post that brings a result": rileyResult(post, root)} {
		t.Run(name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, _ := onePlaceHarness(t, gc, true)
				h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
					time.Sleep(10 * time.Second)
					return map[string]bool{botRiley: true}, true
				}
				authors := h.gw.authors
				h.gw.authors = refusingAuthors{time.Second}
				h.gw.cfg.dispatchSem <- struct{}{}
				admitCompanyRoomMessage(t, h, above)
				<-h.gw.cfg.dispatchSem
				admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
				h.wait()
				h.gw.cfg.dispatchSem <- struct{}{}
				h.sweeps(companyPostWaitPasses + 2)
				h.gw.authors = slowAuthors{authors, time.Second}
				<-h.gw.cfg.dispatchSem
				h.sweeps(2)
				if got, r := h.turns(t, reply); !slices.Equal(got, readersOf(true, "riley "+wakeKindThreadAmbient)) {
					t.Errorf("turns = %v (%s %s), want ollie's and riley's", got, r.Status, r.Reason)
				}
			})
		})
	}
}

// The older of two replies found no place when it came in, and at each sweep the post
// above has the one place. The newer reply's wait ends first, and does not overtake it.
func TestOrderHoldsWhereTheOlderReplyHadNoWorker(t *testing.T) {
	const (
		root   = "1700000001.133000"
		post   = "1700000002.133000"
		first  = "1700000003.133000"
		second = "1700000004.133000"
	)
	gc := newFakeGC(t)
	synctest.Test(t, func(t *testing.T) {
		h, _ := onePlaceHarness(t, gc, true)
		h.gw.authors = refusingAuthors{time.Second}
		admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
		admitCompanyRoomMessage(t, h, replyIn(root, first, "FIRST"))
		h.wait()
		admitCompanyRoomMessage(t, h, replyIn(root, second, "SECOND"))
		h.sweeps(2 * companyPostWaitPasses)
		var got []string
		for _, c := range gc.sessionCalls() {
			for _, word := range []string{"FIRST", "SECOND"} {
				if strings.Contains(c.body, word) {
					got = append(got, word)
				}
			}
		}
		if !slices.Equal(got, []string{"FIRST", "SECOND"}) {
			t.Errorf("ollie got %v, want both in their order", got)
		}
	})
}

// Replies of one thread come to each session in the order in which they were written,
// also when one of them has waited for the post above it. One sweep brings them all.
func TestRepliesThatWaitKeepTheirOrder(t *testing.T) {
	const (
		root   = "1700000001.135000"
		post   = "1700000002.135000"
		first  = "1700000003.135000"
		second = "1700000004.135000"
		third  = "1700000005.135000"
	)
	for _, tc := range []struct {
		name     string
		then     time.Duration // between the first reply and the second
		mute     bool          // Slack never says who wrote the post
		fullOnce bool          // the first reply finds no place when it comes in
		within   time.Duration // the sweep that brings them has run by then
		readers  []string
	}{
		{name: "all are written during the look", then: time.Second, within: time.Minute, readers: []string{"ollie-main", "riley-main"}},
		{name: "the second is written after the look", then: 15 * time.Second, within: time.Minute, readers: []string{"ollie-main", "riley-main"}},
		{name: "the wait comes to its end", then: time.Second, mute: true, within: companyPostWaitPasses * time.Minute, readers: []string{"ollie-main"}},
		{name: "the wait comes to its end, and the first began it late", then: time.Second, mute: true, fullOnce: true, within: (companyPostWaitPasses + 1) * time.Minute, readers: []string{"ollie-main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, connect := unlistedRileyHarness(t, gc.server.URL, true)
				connect()
				h.useInProcess(gc)
				h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
					time.Sleep(10 * time.Second)
					return map[string]bool{botRiley: true}, true
				}
				if tc.mute {
					h.gw.authors = fakeAuthorResolver{transient: map[string]bool{"B0RILEY": true}}
				}
				h.admitAndGoOn(t, rileyThreadPost(post, root, "on it"))
				for range cap(h.gw.cfg.dispatchSem) {
					if tc.fullOnce {
						h.gw.cfg.dispatchSem <- struct{}{}
					}
				}
				admitCompanyRoomMessage(t, h, replyIn(root, first, "FIRST"))
				for len(h.gw.cfg.dispatchSem) > 0 && tc.fullOnce {
					<-h.gw.cfg.dispatchSem
				}
				time.Sleep(tc.then)
				synctest.Wait()
				h.admitAndGoOn(t, replyIn(root, second, "SECOND"))
				h.admitAndGoOn(t, replyIn(root, third, "THIRD"))
				h.sweepsFor(tc.within + 30*time.Second)
				for _, session := range tc.readers {
					var got []string
					for _, c := range gc.sessionCalls() {
						for _, word := range []string{"FIRST", "SECOND", "THIRD"} {
							if strings.Contains(c.path, "/session/"+session+"/") && strings.Contains(c.body, word) {
								got = append(got, word)
							}
						}
					}
					if !slices.Equal(got, []string{"FIRST", "SECOND", "THIRD"}) {
						t.Errorf("%s got %v, want all three in their order", session, got)
					}
				}
			})
		})
	}
}

// A reply that has waited has its route now, and does not get to the session at once. A
// newer reply of the thread does not pass it, and each session gets both, once. When the
// older one ends without landing, the newer one goes on.
func TestNewerReplyDoesNotPassOneThatWaited(t *testing.T) {
	const (
		root   = "1700000001.136000"
		post   = "1700000002.136000"
		first  = "1700000003.136000"
		second = "1700000004.136000"
	)
	for _, tc := range []struct {
		name    string
		noPlace bool          // the first reply finds no place when it comes in
		later   time.Duration // the second comes in this long after the first
		fails   bool          // the first cannot be written down once, after its route is
		files   time.Duration // the first's files take this long to fetch
		gc      time.Duration // gc takes this long over the first
		slow    int32         // this write of the sweep that brings them takes a second
		refused bool          // gc refuses the first for good, and it ends without landing
	}{
		{name: "its delivery fails once", later: time.Second, fails: true},
		{name: "gc takes long over it, and a sweep comes in between", later: time.Second, gc: 90 * time.Second},
		{name: "it found no place when it came in", later: time.Second, noPlace: true, files: 5 * time.Second},
		{name: "it found no place when it came in, and the first write is slow", later: time.Second, noPlace: true, slow: 1},
		{name: "it found no place when it came in, and the second write is slow", later: time.Second, noPlace: true, slow: 2},
		{name: "it found no place when it came in, and gc takes long over it", later: time.Second, noPlace: true, gc: 90 * time.Second},
		{name: "its files are fetched when the newer one comes in", later: time.Minute, files: 5 * time.Second},
		{name: "gc refuses it for good", later: time.Second, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, connect := unlistedRileyHarness(t, gc.server.URL, true)
				connect()
				h.useInProcess(gc)
				inner := h.gw.postClient.Transport
				slow := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodPost {
						body, _ := io.ReadAll(r.Body)
						r.Body = io.NopCloser(bytes.NewReader(body))
						if bytes.Contains(body, []byte("FIRST")) {
							time.Sleep(tc.gc)
							if tc.refused {
								return &http.Response{StatusCode: http.StatusUnprocessableEntity, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader("no"))}, nil
							}
						}
					}
					return inner.RoundTrip(r)
				})}
				h.gw.deliverClient, h.gw.postClient = slow, slow
				h.gw.hydrate = func(msg CompanyMessage) companyHydration {
					if strings.Contains(msg.Text, "FIRST") {
						time.Sleep(tc.files)
					}
					return companyHydration{}
				}
				h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
					time.Sleep(10 * time.Second)
					return map[string]bool{botRiley: true}, true
				}
				var written atomic.Int32
				begun, fault := time.Now(), tc.fails
				h.gw.beforeReceiptUpdate = func() {
					if tc.slow > 0 && time.Since(begun) >= time.Minute && written.Add(1) == tc.slow {
						time.Sleep(time.Second)
					}
					_ = os.Chmod(h.ingressDir, 0o700)
					if !fault {
						return
					}
					if r, _ := h.receipts.Get(roomOrigin(first)); r != nil && r.Status == ingressStatusRouting {
						fault = false
						_ = os.Chmod(h.ingressDir, 0o500)
					}
				}

				ctx, stop := context.WithCancel(context.Background())
				go h.gw.runSweep(ctx)
				h.admitAndGoOn(t, rileyThreadPost(post, root, "on it"))
				for range cap(h.gw.cfg.dispatchSem) - len(h.gw.cfg.dispatchSem) {
					if tc.noPlace {
						h.gw.cfg.dispatchSem <- struct{}{}
					}
				}
				admitCompanyRoomMessage(t, h, replyIn(root, first, "FIRST"))
				for tc.noPlace && len(h.gw.cfg.dispatchSem) > 0 {
					<-h.gw.cfg.dispatchSem
				}
				time.Sleep(tc.later)
				synctest.Wait()
				admitCompanyRoomMessage(t, h, replyIn(root, second, "SECOND"))
				time.Sleep(10 * time.Minute)
				stop()
				h.wait()
				if fault {
					t.Error("nothing failed: this case shows nothing")
				}
				want := []string{"FIRST", "SECOND"}
				if tc.refused {
					want = want[1:]
				}
				for _, session := range []string{"ollie-main", "riley-main"} {
					if got := linesTo(gc, session, "FIRST", "SECOND"); !slices.Equal(got, want) {
						t.Errorf("%s got %v, want %v", session, got, want)
					}
				}
			})
		})
	}
}

// linesTo are those of the words that a session got, in the order of their arrival.
func linesTo(gc *fakeGC, session string, words ...string) (got []string) {
	for _, c := range gc.sessionCalls() {
		for _, word := range words {
			if strings.Contains(c.path, "/session/"+session+"/") && strings.Contains(c.body, word) {
				got = append(got, word)
			}
		}
	}
	return got
}

// Only a bot's post that stands above an untagged reply and is not decided holds it.
func TestWhatDoesNotHoldAReply(t *testing.T) {
	const (
		root  = "1700000001.140000"
		above = "1700000002.140000"
		reply = "1700000003.140000"
		below = "1700000004.140000"
	)
	outside := func(ts string) slackMessageEvent { return botEvent("B0OUTSIDE", "", "", ts, root, "deployed", nil) }
	for _, tc := range []struct {
		name   string
		other  slackMessageEvent
		change func(r *IngressReceipt)
		text   string
		holds  bool
	}{
		{name: "an undecided post", other: outside(above), holds: true},
		{name: "a post in another thread", other: botEvent("B0OUTSIDE", "", "", above, "1700000000.140000", "deployed", nil)},
		{name: "a post below the reply", other: outside(below)},
		{name: "a person's message", other: replyIn(root, above, "me too")},
		{name: "a reply with a tag", other: outside(above), text: "<@" + botOllie + "> any update?"},
		{name: "a post whose bot Slack has refused to show", other: outside(above), change: func(r *IngressReceipt) {
			r.Reason, r.RecoveryReason, r.RecoveryAttempts = peerParkResolutionPending, peerParkResolutionPending, 1
		}},
		{name: "a post that waits for the record of its task", other: outside(above), change: func(r *IngressReceipt) {
			r.Reason, r.RecoveryReason = peerParkCorrelationPending, peerParkCorrelationPending
		}},
		{name: "a post that has ended", other: outside(above), change: func(r *IngressReceipt) { r.Status = ingressStatusNoDelivery }},
		{name: "a post whose author counts", other: outside(above), change: func(r *IngressReceipt) { r.ThreadParticipantAgent = "ollie" }},
		{name: "a post that has its targets", other: outside(above), change: func(r *IngressReceipt) {
			r.Status = ingressStatusRouting
			r.Targets = map[string]TargetDelivery{"s": {Session: "s", Status: companyTargetPending}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			df, bf := baseDirectoryFile(), baseBindingsFile()
			h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
			h.openBarrier()
			event, _ := json.Marshal(tc.other)
			other := &IngressReceipt{Origin: roomOrigin(tc.other.TS), Status: ingressStatusReceived, Event: event, ThreadRootTS: tc.other.ThreadTS}
			if tc.change != nil {
				tc.change(other)
			}
			if _, _, err := h.receipts.Admit(other); err != nil {
				t.Fatal(err)
			}
			text := tc.text
			if text == "" {
				text = "any update?"
			}
			admitCompanyRoomMessage(t, h, replyIn(root, reply, text))
			h.wait()
			got, r := h.turns(t, reply)
			if held := r.Reason == companyReasonPostAbove; held != tc.holds || len(got) == 1 == tc.holds {
				t.Errorf("the reply stands at %s %q with turns %v, want it held: %t", r.Status, r.Reason, got, tc.holds)
			}
		})
	}
}

// The post's worker has put the author on the receipt, and has not told the index in
// memory yet. A reply that is decided in that moment finds the author all the same.
func TestReplyFindsAPostThatIsOnlyOnTheReceipt(t *testing.T) {
	const root = "1700000001.150000"
	gc := newFakeGC(t)
	h, connect := unlistedRileyHarness(t, gc.server.URL, false)
	connect()
	h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
		return map[string]bool{botRiley: true}, true
	}
	if !h.gw.loadThreadParticipants() {
		t.Fatal("the index is not loaded")
	}
	post := &IngressReceipt{Origin: roomOrigin("1700000002.150000"), Status: ingressStatusNoDelivery, ThreadRootTS: root, ThreadParticipantAgent: "riley"}
	if _, _, err := h.receipts.Admit(post); err != nil {
		t.Fatal(err)
	}
	const reply = "1700000003.150000"
	admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
	h.wait()
	if got, r := h.turns(t, reply); !slices.Equal(got, []string{"riley " + wakeKindThreadAmbient}) {
		t.Errorf("turns = %v (%s %s), want riley's", got, r.Status, r.Reason)
	}
}

// A thread's receipts are the root's, and those of what stands in the thread. That holds
// too for a root whose time is not written as Slack writes it.
func TestThreadReceiptsFromTheRootOn(t *testing.T) {
	gc := newFakeGC(t)
	h, _ := unlistedRileyHarness(t, gc.server.URL, false)
	for ts, root := range map[string]string{
		"1700000001.155000": "1700000001.155000", "1700000002.155000": "1700000001.155000", "x-1.155000": "1700000001.155000",
		"1700000000.155000": "1700000000.155000", "1700000003.155000": "1700000000.155000", "1700000004.155000": "odd",
	} {
		if _, _, err := h.receipts.Admit(&IngressReceipt{Origin: roomOrigin(ts), Status: ingressStatusReceived, ThreadRootTS: root}); err != nil {
			t.Fatal(err)
		}
	}
	for root, want := range map[string][]string{
		"1700000001.155000": {"1700000001.155000", "1700000002.155000", "x-1.155000"},
		"odd":               {"1700000004.155000"},
	} {
		receipts, err := h.receipts.ThreadReceipts(testTeamID, testChannelID, root)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range receipts {
			got = append(got, r.Origin.TS)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("the thread of %s has %v, want %v", root, got, want)
		}
	}
}

// A look for the post says one thing and a later look says the other. A reply reaches
// the agent only when the post that it answers counts.
func TestReplyNeverCountsOnARefusedPost(t *testing.T) {
	const (
		root  = "1700000001.160000"
		post  = "1700000002.160000"
		reply = "1700000003.160000"
	)
	with, without := map[string]bool{botRiley: true}, map[string]bool{botOllie: true}
	for _, tc := range []struct {
		name          string
		first, second map[string]bool
		took          time.Duration // of the second look; the first takes ten seconds
	}{
		{name: "the second list alone has the agent, and comes last", first: without, second: with, took: 20 * time.Second},
		{name: "the second list alone has the agent, and comes first", first: without, second: with, took: 2 * time.Second},
		{name: "the first list alone has the agent, and comes first", first: with, second: without, took: 20 * time.Second},
		{name: "the first list alone has the agent, and comes last", first: with, second: without, took: 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, connect := unlistedRileyHarness(t, gc.server.URL, false)
				connect()
				h.useInProcess(gc)
				var looks atomic.Int32
				h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
					if looks.Add(1) == 1 {
						time.Sleep(10 * time.Second)
						return tc.first, true
					}
					time.Sleep(tc.took)
					return tc.second, true
				}
				h.admitAndGoOn(t, rileyThreadPost(post, root, "on it"))
				admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
				h.sweeps(3)
				got, r := h.turns(t, reply)
				_, above := h.turns(t, post)
				if len(got) > 0 && above.ThreadParticipantAgent == "" {
					t.Errorf("the reply reached %v, and the post above it does not count (%d looks)", got, looks.Load())
				}
				if !isTerminalStatus(r.Status) {
					t.Errorf("the reply is still open: %s %s", r.Status, r.Reason)
				}
			})
		})
	}
}
