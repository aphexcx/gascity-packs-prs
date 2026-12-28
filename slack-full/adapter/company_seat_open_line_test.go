package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// company_seat_open_line_test.go: one line wakes a seat once, also on a road
// that keeps a line open until a turn was given it (gp-rhakg beside gp-stu6i).
// The mention-only lane goes on with a person's line for a day. What the seat's
// own copy of that line may do meanwhile goes by what gc said of the lane's.

const laneSeat = "mayor-session"

// withSeatLedger lets the seat's own app hear the lane's channel too, puts a
// stand-in where the lane calls Slack, and gives the adapter a stop to make.
func (l *openLane) withSeatLedger(t *testing.T) (*seatLineLedger, *reactionRecorder) {
	t.Helper()
	slackStub, reactions := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	l.cfg.draining = &atomic.Bool{}
	g := l.cfg.companyGateway
	g.seatLines, g.dirStore, g.dmBindStore = newSeatLineLedger(), &companyDirectoryStore{}, &dmBindingsStore{}
	g.agentApps = &agentAppsStore{snap: &AgentApps{byAppID: map[string]*AgentApp{ollieAppID: {APIAppID: ollieAppID}}}}
	return g.seatLines, reactions
}

const (
	ownCopyWaits     = "waits"
	ownCopyWakes     = "wakes the seat"
	ownCopyStandDown = "stands down"
)

// ownCopy asks for the line as the seat's own copy does.
func ownCopy(ledger *seatLineLedger, ts string) string {
	switch woken, busy := ledger.take("C1", ts, []string{laneSeat}); {
	case woken:
		return ownCopyStandDown
	case busy != nil:
		return ownCopyWaits
	}
	return ownCopyWakes
}

func TestSeatClaimWhileTheLaneKeepsTheLineOpen(t *testing.T) {
	nothing := func(int, string, string) string { return "" }
	refused := func(int, string, string) string { return refusedHooksRunning }
	for _, tc := range []struct {
		name    string
		refuse  func(int, string, string) string
		arrange func(l *openLane)
		steps   int // of the lane after its first post
		want    string
	}{
		{"gc took nothing of it", refused, func(*openLane) {}, 0, ownCopyWakes},
		{"gc took nothing of it, tried again", refused, func(*openLane) {}, 3, ownCopyWakes},
		{"gc typed it and no turn was given it", nothing, func(l *openLane) { l.gc.typedAway(1) }, 0, ownCopyStandDown},
		{"a turn was given it", nothing, func(*openLane) {}, 0, ownCopyStandDown},
		{"nobody knows how the post ended", nothing, func(l *openLane) {
			l.gc.drop = func(int) bool { return true }
			l.gc.transcript = "unreadable"
		}, 1, ownCopyWaits},
		{"it waits behind an older line", nothing, func(l *openLane) {
			l.cfg.mentionOnlyOrder.set(laneSeat, "1.000001", true)
		}, 0, ownCopyWaits},
		{"gc knows no such session", nothing, func(l *openLane) {
			l.gc.status, l.gc.conflict = func(int) int { return http.StatusNotFound }, `{"code":"session-not-found"}`
		}, 0, ownCopyWakes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newOpenLane(t, tc.refuse)
			ledger, _ := l.withSeatLedger(t)
			tc.arrange(l)
			in := l.line("order twelve more")
			l.goOn(l.first(in), in, tc.steps, 30*time.Second)
			if got := ownCopy(ledger, in.ProviderMessageID); got != tc.want {
				t.Fatalf("the seat's own copy %s, want: %s", got, tc.want)
			}
		})
	}
}

// gc refused the lane's post, so the seat's own copy went first. The lane is
// done with the line: it posts no second copy, holds no newer line back, and
// takes its warning sign off again.
func TestSeatClaimTheLaneLeavesARefusedLineToTheOwnCopy(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return refusedHooksRunning })
	ledger, reactions := l.withSeatLedger(t)
	in := l.line("order twelve more")
	ts := in.ProviderMessageID
	o := l.goOn(l.first(in), in, 11, 30*time.Second) // past the age at which the sign is set
	l.mustBeOpen(t, "while gc refuses it", o)
	if got := ownCopy(ledger, ts); got != ownCopyWakes {
		t.Fatalf("the seat's own copy %s, want: %s", got, ownCopyWakes)
	}
	before, _ := l.gc.counts()
	o = l.goOn(o, in, 3, 30*time.Second)
	if posts, _ := l.gc.counts(); posts != before || len(o.settled) != 1 || len(o.uncertain) != 0 {
		t.Fatalf("posts=%d settled=%d open=%d, want %d, 1 and 0", posts, len(o.settled), len(o.uncertain), before)
	}
	if holds, _ := l.cfg.mentionOnlyOrder.older(laneSeat, "9999999999.000000"); holds {
		t.Error("the line still holds newer ones back")
	}
	if d := l.cfg.mentionOnlyDeliveries.forSession(laneSeat); len(d) != 0 {
		t.Errorf("records = %+v, want none of a line the lane never brought", d)
	}
	if _, wait := l.cfg.channelClaims.begin(mentionOnlyDeliveryClaimKey(laneSeat, "C1", ts)); wait != nil {
		t.Error("a twin of the event would wait for ever")
	}
	dispatchInflightWG.Wait()
	reactions.mu.Lock()
	defer reactions.mu.Unlock()
	signs := map[string]int{}
	for _, c := range reactions.calls {
		if c.timestamp == ts && c.name == "warning" {
			signs[c.op]++
		}
	}
	if signs["add"] != 1 || signs["remove"] != 1 {
		t.Errorf("warning signs = %v, want one set and taken off", signs)
	}
}

// A start puts every line of the last run on record, so that no newer one goes
// ahead of it. One that the seat's own copy had already holds none back.
func TestSeatClaimALineTheOwnCopyHasHoldsNoNewerOne(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	ledger, _ := l.withSeatLedger(t)
	in := l.line("order twelve more")
	l.cfg.mentionOnlyOrder.set(laneSeat, in.ProviderMessageID, true)
	if got := ownCopy(ledger, in.ProviderMessageID); got != ownCopyWakes {
		t.Fatalf("the seat's own copy %s, want: %s", got, ownCopyWakes)
	}
	if o := l.first(in); len(o.settled) != 1 {
		t.Fatalf("settled=%d, want the lane done with the line", len(o.settled))
	}
	if holds, _ := l.cfg.mentionOnlyOrder.older(laneSeat, "9999999999.000000"); holds {
		t.Error("the line still holds newer ones back")
	}
}

// A post whose end stays unknown keeps the own copy waiting for seatRoadLimit,
// and no longer, however long the lane goes on.
func TestSeatClaimALaneThatTakesTooLongLetsTheOwnCopyGo(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	ledger, _ := l.withSeatLedger(t)
	l.gc.drop, l.gc.transcript = func(int) bool { return true }, "unreadable"
	in := l.line("order twelve more")
	o := l.first(in)
	l.mustBeOpen(t, "after a post with no known end", o)
	_, busy := ledger.take("C1", in.ProviderMessageID, []string{laneSeat})
	o.uncertain[0].seatHold.since = time.Now().Add(-2 * seatRoadLimit)
	o = l.goOn(o, in, 1, 30*time.Second)
	select {
	case <-busy:
	default:
		t.Fatal("the waiting copy was not told")
	}
	if got := ownCopy(ledger, in.ProviderMessageID); got != ownCopyWakes {
		t.Fatalf("the seat's own copy %s, want: %s", got, ownCopyWakes)
	}
	if o = l.goOn(o, in, 1, 30*time.Second); len(o.settled) != 1 {
		t.Fatalf("settled=%d open=%d, want the lane done with the line", len(o.settled), len(o.uncertain))
	}
}

// The adapter stops while the lane works. The own copy hears what is known: a
// line that may be in the session is its own, one that is not is free.
func TestSeatClaimAStopEndsTheLanesHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(l *openLane)
		want    string
	}{
		{"nobody knows how the post ended", func(l *openLane) {
			l.gc.drop, l.gc.transcript = func(int) bool { return true }, "unreadable"
		}, ownCopyStandDown},
		{"it waits behind an older line", func(l *openLane) {
			l.cfg.mentionOnlyOrder.set(laneSeat, "1.000001", true)
		}, ownCopyWakes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			ledger, _ := l.withSeatLedger(t)
			tc.arrange(l)
			in := l.line("order twelve more")
			o := l.first(in)
			if got := ownCopy(ledger, in.ProviderMessageID); got != ownCopyWaits {
				t.Fatalf("before the stop the seat's own copy %s, want: %s", got, ownCopyWaits)
			}
			l.cfg.draining.Store(true)
			retryMentionOnlyFailed(l.cfg, l.lane, o, in)
			if got := ownCopy(ledger, in.ProviderMessageID); got != tc.want {
				t.Fatalf("after it the seat's own copy %s, want: %s", got, tc.want)
			}
		})
	}
}

// Both apps' copies through the whole road of a directory room that omits the seat:
// gc refuses the lane's post, the seat's own copy wakes nobody, and the lane's own
// second try wakes her once.
func TestSeatClaimRoomLaneRefusedThenSeatCopyWakesOnce(t *testing.T) {
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{time.Second}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
	stub := &laneGCStub{postReplies: []gcReply{{http.StatusServiceUnavailable, "starting"}, syncReceipt("r2", "delivered")}}
	h := setupRoomLane(t, stub)
	ev := seatLine(testChannelID, claimLineTS, roomLaneRoads[0].text)
	admitCompanyRoomMessage(t, h, ev)
	within(t, func() bool { return postsTo(stub, "sage") == 1 })
	sendSeatLine(t, h, sageAppID, ev)
	h.wait()
	if n := postsTo(stub, "sage"); n != 2 {
		t.Fatalf("posts = %d, want 2: the refused one and the lane's second", n)
	}
	r, err := h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: claimLineTS})
	if err != nil || r == nil || len(r.MentionOnlyPending) != 0 {
		t.Fatalf("the switchboard's receipt = %+v (%v), want nothing left for the next start", r, err)
	}
}

// ---- the seat's own road beside main's rules ---------------------------------

// The reminder has the compact form, so a look into the session knows the line.
// One that a look does not know is posted a second time.
func TestSeatChannelReminderIsKnownInTheSession(t *testing.T) {
	for _, tc := range []struct{ name, text, kind string }{
		{"untagged", "is the report ready?", "(human): "},
		{"tagged", "<@U0AAAAAA1> is the report ready?", "(human, targeted): "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			sendSeatLine(t, h, ollieAppID, seatLine(seatOpenChannel, claimLineTS, tc.text))
			wantWoken(t, gc, "ollie")
			body := gc.sessionCalls()[0].body
			if !strings.Contains(body, tc.kind) || !strings.Contains(body, companySurfaceSeatChannel.note) {
				t.Errorf("reminder lacks %q or where its answer goes: %s", tc.kind, body)
			}
			r := seatReceipt(t, h)
			for _, td := range r.Targets {
				if stands, _ := companyLineMatch(r, td).in(body); !stands {
					t.Errorf("a look does not know the line: %s", body)
				}
			}
		})
	}
}

// A person's line stays open until a turn of the seat was given it, and only
// then does it count as delivered and the 👀 stand for it.
func TestSeatChannelLineIsDeliveredWhenATurnWasGivenIt(t *testing.T) {
	h := newSeatHarness(t)
	h.gw.visibleAcks = true
	seat := seatNames[0]
	h.gc.typedAway(1)
	h.gc.leave() // nobody is at the pane
	ts := slackTSFromTime(h.now())
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: seatOpenChannel, TS: ts, AppID: seatApp(seat)}
	sendSeatLine(t, h.companyHarness, seatApp(seat), seatLine(seatOpenChannel, ts, "is the report ready?"))
	state := func() (*IngressReceipt, TargetDelivery) {
		r, err := h.gw.store().Get(origin)
		if err != nil || r == nil || len(r.Targets) != 1 {
			t.Fatalf("the seat's receipt: %+v (%v)", r, err)
		}
		for _, td := range r.Targets {
			return r, td
		}
		return nil, TargetDelivery{}
	}
	if r, td := state(); r.Status != ingressStatusRouting || !td.typed() || r.AckState != ackStateNone {
		t.Fatalf("typed at an empty pane: status=%s target=%+v ack=%q, want it open and no mark", r.Status, td, r.AckState)
	}
	h.gc.handoff(h.now())
	for i := 0; i < 4; i++ {
		h.sweepAfter(time.Minute)
	}
	if r, _ := state(); r.Status != ingressStatusDelivered {
		t.Fatalf("status=%s, want delivered by the next conversation", r.Status)
	}
}

// Whom a road reached is asked of gc each time: a remembered name may be
// another session's by now, and the seat would lose the line to it.
func TestSeatClaimDoesNotGoByARememberedName(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	h.gw.cfg.sessionIdentities = newSessionIdentities()
	h.gw.cfg.sessionIdentities.keep(gcSessionIdentityRecord{ID: "ollie", Name: "ollie", Alias: "a-former-name"})
	road, _ := h.gw.seatLines.hold(seatOpenChannel, claimLineTS, []string{"a-former-name"})
	road.leave(true)
	sendSeatLine(t, h, ollieAppID, seatLine(seatOpenChannel, claimLineTS, "is the report ready?"))
	wantWoken(t, gc, "ollie")
}

// A posts-only row gives a session the agent's app for its posts, and nothing
// else: its reactions are the switchboard's, as those of any other session.
func TestSeatReactOfAPostsOnlySessionIsTheSwitchboards(t *testing.T) {
	for _, tokenThere := range []bool{true, false} {
		gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
			"ci-back": {"id": "ci-back", "alias": "back-desk", "session_name": "back-desk"},
		})
		df := standardSeatDirectory()
		bf := companyBindingsFile{SchemaVersion: 1, PostsOnly: backDeskPostsOnly}
		dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
		fix := newSeatPublishFixture(t, gcSrv.URL, &df, &bf, &dmf, writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken}))
		if !tokenThere {
			dropBoxesToken(t, fix)
		}
		rec := stubSeatSlack(t, func(string, string) string { return `{"ok":true}` })
		if got := reactAs(t, fix, "ci-back", false); got["delivered"] != true || rec.list() != "reactions.add switchboard" {
			t.Errorf("token there: %t: answer = %v, Slack calls = [%s], want one of the switchboard's", tokenThere, got, rec.list())
		}
	}
}
