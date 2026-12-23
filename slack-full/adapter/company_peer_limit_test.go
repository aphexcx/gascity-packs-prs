package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// company_peer_limit_test.go: seats can wake each other with live tags, but
// only peerTurnLimit times in a row in one thread before a human writes there.

const botCasey = "U0AAAAAA3"

// peerLimitRoom drives posts of three seats and a human into one room.
type peerLimitRoom struct {
	*companyHarness
	t    *testing.T
	gc   *fakeGC
	logs func() string
}

func newPeerLimitRoom(t *testing.T) *peerLimitRoom {
	t.Helper()
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "casey", AppID: "A0AAAAAA3", BotUserID: botCasey})
	df.Rooms[0].Members = append(df.Rooms[0].Members, "casey")
	df.Rooms[0].MentionWake = append(df.Rooms[0].MentionWake, "casey")
	bf := baseBindingsFile()
	bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "casey", Session: "casey-main"})
	gc := newFakeGC(t)
	r := &peerLimitRoom{companyHarness: newCompanyHarness(t, gc.server.URL, &df, &bf, 16), t: t, gc: gc}
	r.start()
	logs, restore := captureLog(t)
	t.Cleanup(restore)
	r.logs = logs
	return r
}

// start wires what a new gateway needs, at the first start and after reopen.
func (r *peerLimitRoom) start() {
	setFixedClock(r.companyHarness)
	r.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0OLLIE": {UserID: botOllie, AppID: "A0AAAAAA1"},
		"B0RILEY": {UserID: botRiley, AppID: "A0AAAAAA2"},
		"B0CASEY": {UserID: botCasey, AppID: "A0AAAAAA3"},
	}}
	r.openBarrier()
}

// seatPost is a post of the named seat in thread root that tags others.
func seatPost(seat, ts, root string, meta json.RawMessage, tags ...string) slackMessageEvent {
	ids := map[string][3]string{
		"ollie": {"B0OLLIE", botOllie, "A0AAAAAA1"},
		"riley": {"B0RILEY", botRiley, "A0AAAAAA2"},
		"casey": {"B0CASEY", botCasey, "A0AAAAAA3"},
	}
	text := "your turn"
	for _, tag := range tags {
		text = "<@" + ids[tag][1] + "> " + text
	}
	return botEvent(ids[seat][0], ids[seat][1], ids[seat][2], ts, root, text, meta)
}

func limitTS(n int) string { return fmt.Sprintf("1700000000.%06d", 200000+n) }

func limitOrigin(ts string) ReceiptOrigin {
	return ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts}
}

// post admits ev, waits for its delivery, and returns the sessions it woke.
func (r *peerLimitRoom) post(ev slackMessageEvent) string {
	r.t.Helper()
	before := len(r.gc.sessionCalls())
	if _, handled := r.admitViaHandler(r.t, ev, 0); !handled {
		r.t.Fatalf("post %s not handled", ev.TS)
	}
	r.wait()
	var woken []string
	for _, c := range r.gc.sessionCalls()[before:] {
		_, rest, _ := strings.Cut(c.path, "/session/")
		session, _, _ := strings.Cut(rest, "/")
		woken = append(woken, strings.TrimSuffix(session, "-main"))
	}
	return strings.Join(woken, ",")
}

func (r *peerLimitRoom) want(ev slackMessageEvent, woken string) {
	r.t.Helper()
	if got := r.post(ev); got != woken {
		r.t.Fatalf("post %s woke %q, want %q", ev.TS, got, woken)
	}
}

// turns posts n live tags in turn between ollie and riley; each must wake.
func (r *peerLimitRoom) turns(from, n int, root string) {
	r.t.Helper()
	seats := []string{"ollie", "riley"}
	for i := 0; i < n; i++ {
		author, tagged := seats[i%2], seats[(i+1)%2]
		r.want(seatPost(author, limitTS(from+i), root, nil, tagged), tagged)
	}
}

// wantWithheld asserts that the post at ts ended as the limit says.
func (r *peerLimitRoom) wantWithheld(ts string) {
	r.t.Helper()
	got, err := r.receipts.Get(limitOrigin(ts))
	if err != nil || got == nil {
		r.t.Fatalf("receipt %s: %v, %v", ts, got, err)
	}
	if got.Status != ingressStatusNoDelivery || got.Reason != "peer_turn_limit" || len(got.Targets) != 0 {
		r.t.Fatalf("receipt %s: status=%s reason=%q targets=%v, want no_delivery, peer_turn_limit, none",
			ts, got.Status, got.Reason, got.Targets)
	}
}

func (r *peerLimitRoom) limitLines() []string {
	var out []string
	for _, line := range strings.Split(r.logs(), "\n") {
		if strings.Contains(line, "peer turn limit") {
			out = append(out, line)
		}
	}
	return out
}

func limitHuman(ts, root, text string) slackMessageEvent {
	ev := humanMessage(ts, text)
	ev.ThreadTS = root
	return ev
}

// TestPeerLimitHumanTurnResets: any human post in the thread lets the seats
// wake each other three more times, whomever it tagged and whether or not it
// woke anyone.
func TestPeerLimitHumanTurnResets(t *testing.T) {
	for _, tc := range []struct{ name, text, woken string }{
		{"tags nobody", "go on", "ollie,riley"}, // both wrote in the thread
		{"tags a seat", "<@" + botRiley + "> go on", "riley"},
		{"tags someone who is no seat", "<@U0HUMAN02> look", "ollie,riley"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPeerLimitRoom(t)
			r.turns(0, peerTurnLimit, humanRootTS)
			r.want(seatPost("riley", limitTS(10), humanRootTS, nil, "ollie"), "")
			r.wantWithheld(limitTS(10))
			if got := r.post(limitHuman(limitTS(20), humanRootTS, tc.text)); len(got) != len(tc.woken) {
				t.Fatalf("human post woke %q, want %q", got, tc.woken)
			}
			r.turns(30, peerTurnLimit, humanRootTS)
			r.want(seatPost("riley", limitTS(40), humanRootTS, nil, "ollie"), "")
			r.wantWithheld(limitTS(40))
		})
	}
	t.Run("wakes nobody", func(t *testing.T) {
		r := newPeerLimitRoom(t)
		r.turns(0, peerTurnLimit, humanRootTS)
		// The human's receipt is stored, but its delivery has not run yet.
		raw, _ := json.Marshal(limitHuman(limitTS(20), humanRootTS, "go on"))
		if created, _, err := r.receipts.Admit(&IngressReceipt{
			Origin: limitOrigin(limitTS(20)), Event: raw, ThreadRootTS: humanRootTS,
		}); err != nil || !created {
			t.Fatalf("admit: %v %v", created, err)
		}
		r.turns(30, peerTurnLimit, humanRootTS)
		r.want(seatPost("riley", limitTS(40), humanRootTS, nil, "ollie"), "")
	})
}

// TestPeerLimitIsNotResetByABot: a webhook's post, the switchboard's post and a
// seat's post without a tag are not human turns.
func TestPeerLimitIsNotResetByABot(t *testing.T) {
	r := newPeerLimitRoom(t)
	r.turns(0, peerTurnLimit, humanRootTS)
	r.want(botEvent("B0WEBHOOK", "U0WEBHOOK", "A0WEBHOOK", limitTS(10), humanRootTS, "build passed", nil), "")
	r.want(seatPost("casey", limitTS(11), humanRootTS, nil), "")
	r.want(seatPost("riley", limitTS(12), humanRootTS, nil, "ollie"), "")
	r.wantWithheld(limitTS(12))
}

// TestPeerLimitIsPerThread: another thread of the room, and a human post
// outside the thread, are not part of its count.
func TestPeerLimitIsPerThread(t *testing.T) {
	const otherRoot = "1700000000.000101"
	r := newPeerLimitRoom(t)
	r.turns(0, peerTurnLimit, humanRootTS)
	r.want(seatPost("riley", otherRoot, "", nil, "ollie"), "ollie") // the root is the thread's first turn
	r.turns(10, peerTurnLimit-1, otherRoot)
	r.want(humanMessage(limitTS(20), "hello room"), "ollie")
	r.want(seatPost("riley", limitTS(30), humanRootTS, nil, "ollie"), "")
	r.wantWithheld(limitTS(30))
	r.want(seatPost("riley", limitTS(31), otherRoot, nil, "ollie"), "")
	r.wantWithheld(limitTS(31))
}

// TestPeerLimitCountsAnEventOnce: Slack's retries, a replay and an operator's
// redrive of a post add nothing to the count and take back no wake.
func TestPeerLimitCountsAnEventOnce(t *testing.T) {
	r := newPeerLimitRoom(t)
	first := seatPost("ollie", limitTS(0), humanRootTS, nil, "riley")
	r.want(first, "riley")
	for retry := 1; retry <= 3; retry++ {
		r.admitViaHandler(t, first, retry)
		r.wait()
		r.gw.deliverReceipt(limitOrigin(first.TS))
	}
	if n := len(r.gc.sessionCalls()); n != 1 {
		t.Fatalf("retries delivered again: %d calls", n)
	}
	r.turns(1, peerTurnLimit-1, humanRootTS)

	last := seatPost("riley", limitTS(10), humanRootTS, nil, "ollie")
	r.want(last, "")
	r.admitViaHandler(t, last, 1)
	r.gw.triggerDelivery(limitOrigin(last.TS))
	if err := r.gw.recoverPending(); err != nil {
		t.Fatal(err)
	}
	r.wait()
	r.wantWithheld(last.TS)
	if lines := r.limitLines(); len(lines) != 1 {
		t.Fatalf("log lines = %q, want one", lines)
	}
	if n := len(r.gc.sessionCalls()); n != peerTurnLimit {
		t.Fatalf("calls = %d, want %d", n, peerTurnLimit)
	}

	// An operator's redrive measures the post again; the answer is the same.
	withheld, _ := r.receipts.Get(limitOrigin(last.TS))
	if _, err := r.gw.applyRedrive(withheld, companyRedriveRequest{}); err != nil {
		t.Fatal(err)
	}
	r.gw.triggerDelivery(limitOrigin(last.TS))
	r.wait()
	r.wantWithheld(last.TS)
	delivered, _ := r.receipts.Get(limitOrigin(first.TS))
	if delivered.Status != ingressStatusDelivered {
		t.Fatalf("first post is %s, want still delivered", delivered.Status)
	}
}

// TestPeerLimitCountsATwoSeatPostOnce: a post is one turn however many seats it
// tags, and at the limit it wakes none of them, with one line for all.
func TestPeerLimitCountsATwoSeatPostOnce(t *testing.T) {
	r := newPeerLimitRoom(t)
	if got := r.post(seatPost("ollie", limitTS(0), humanRootTS, nil, "riley", "casey")); len(got) != len("riley,casey") {
		t.Fatalf("woke %q, want riley and casey", got)
	}
	r.turns(1, peerTurnLimit-1, humanRootTS)
	r.want(seatPost("ollie", limitTS(10), humanRootTS, nil, "riley", "casey"), "")
	r.wantWithheld(limitTS(10))
	lines := r.limitLines()
	if len(lines) != 1 || !strings.Contains(lines[0], "author=ollie") ||
		!strings.Contains(lines[0], "riley") || !strings.Contains(lines[0], "casey") {
		t.Fatalf("log lines = %q, want one with ollie, riley and casey", lines)
	}
}

// delegate posts a delegation from ollie to riley and its result, and asserts
// that both arrive as what they are.
func (r *peerLimitRoom) delegate(n int, tags ...string) {
	r.t.Helper()
	nonce := fmt.Sprintf("gcs-%020d", n)
	rec := pendingRecord(limitTS(n))
	rec.Nonce = nonce
	writeHarnessRecord(r.t, r.companyHarness, rec)
	ask := seatPost("ollie", limitTS(n), humanRootTS, json.RawMessage(
		`{"event_type":"gc_delegation","event_payload":{"v":1,"nonce":"`+nonce+`","requester":"ollie","target":"riley"}}`),
		append([]string{"riley"}, tags...)...)
	r.want(ask, "riley")
	r.wantKind(limitTS(n), wakeKindPeerDelegation)
	r.want(seatPost("riley", limitTS(n+1), humanRootTS, resultMetadata(nonce, limitTS(n)), "ollie"), "ollie")
	r.wantKind(limitTS(n+1), wakeKindPeerResult)
}

func (r *peerLimitRoom) wantKind(ts, kind string) {
	r.t.Helper()
	got, _ := r.receipts.Get(limitOrigin(ts))
	if got == nil || got.Status != ingressStatusDelivered || len(got.Targets) != 1 {
		r.t.Fatalf("receipt %s = %+v, want one delivered target", ts, got)
	}
	for _, td := range got.Targets {
		if td.Kind != kind {
			r.t.Fatalf("receipt %s woke as %s, want %s", ts, td.Kind, kind)
		}
	}
}

// TestPeerLimitLeavesDelegationsAlone: delegations and results always arrive,
// before the limit and past it, and they neither use up the count nor reset it.
func TestPeerLimitLeavesDelegationsAlone(t *testing.T) {
	r := newPeerLimitRoom(t)
	for n := 0; n < 10; n += 2 {
		r.delegate(n)
	}
	r.turns(10, peerTurnLimit, humanRootTS)
	for n := 20; n < 30; n += 2 {
		r.delegate(n)
	}
	r.want(seatPost("riley", limitTS(30), humanRootTS, nil, "ollie"), "")
	r.wantWithheld(limitTS(30))
}

// TestPeerLimitWithholdsOnlyTheFurtherSeat: a delegation's body can tag another
// seat with an ordinary live tag. Past the limit that tag wakes nobody, and the
// delegation still arrives.
func TestPeerLimitWithholdsOnlyTheFurtherSeat(t *testing.T) {
	r := newPeerLimitRoom(t)
	r.turns(0, peerTurnLimit, humanRootTS)
	r.delegate(10, "casey")
	lines := r.limitLines()
	if len(lines) != 1 || !strings.Contains(lines[0], "casey") || strings.Contains(lines[0], "riley") {
		t.Fatalf("log lines = %q, want one that names casey and not riley", lines)
	}
}

// TestPeerLimitLetsALateResultThrough: a result that can no longer claim its
// delegation wakes the requester as peer_input. The requester still waits for
// it, so the limit does not hold it back.
func TestPeerLimitLetsALateResultThrough(t *testing.T) {
	r := newPeerLimitRoom(t)
	rec := pendingRecord(delegationTS)
	rec.CreatedAt = "2026-07-10T12:00:00Z" // a week ago: past its TTL
	writeHarnessRecord(t, r.companyHarness, rec)
	r.turns(0, peerTurnLimit, humanRootTS)
	r.want(seatPost("riley", limitTS(10), humanRootTS, resultMetadata(fixtureNonce, delegationTS), "ollie"), "ollie")
	r.wantKind(limitTS(10), wakeKindPeerInput)
	r.want(seatPost("ollie", limitTS(11), humanRootTS, nil, "riley"), "")
	r.wantWithheld(limitTS(11))
}

// TestPeerLimitSurvivesARestart: the count is read from the stored receipts.
func TestPeerLimitSurvivesARestart(t *testing.T) {
	r := newPeerLimitRoom(t)
	r.turns(0, 2, humanRootTS)
	r.reopen(t, r.gc.server.URL, 16)
	r.start()
	r.turns(2, peerTurnLimit-2, humanRootTS)
	r.reopen(t, r.gc.server.URL, 16)
	r.start()
	r.want(seatPost("riley", limitTS(10), humanRootTS, nil, "ollie"), "")
	r.wantWithheld(limitTS(10))
}

// TestPeerLimitHoldsForPostsAtTheSameTime: posts handled side by side cannot
// all read the count before one of them is on it.
func TestPeerLimitHoldsForPostsAtTheSameTime(t *testing.T) {
	r := newPeerLimitRoom(t)
	for i := 0; i < 3*peerTurnLimit; i++ {
		if _, handled := r.admitViaHandler(t, seatPost("ollie", limitTS(i), humanRootTS, nil, "riley"), 0); !handled {
			t.Fatalf("post %d not handled", i)
		}
	}
	r.wait()
	if n := len(r.gc.sessionCalls()); n != peerTurnLimit {
		t.Fatalf("calls = %d, want %d", n, peerTurnLimit)
	}
}

// TestPeerLimitSkipsAnUnboundSeat: a tag of a seat without a session wakes
// nobody, so it is no turn.
func TestPeerLimitSkipsAnUnboundSeat(t *testing.T) {
	r := newPeerLimitRoom(t)
	bf := baseBindingsFile() // casey has no binding here
	binds, _, err := ParseCompanyBindings(marshalBindings(t, bf), r.dirStore.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	r.bindStore.set(binds)
	for i := 0; i < peerTurnLimit; i++ {
		r.want(seatPost("ollie", limitTS(i), humanRootTS, nil, "casey"), "")
	}
	r.turns(10, peerTurnLimit, humanRootTS)
}

// TestPeerLimitGivesNoSignOfWork: a withheld post gets no arrival
// acknowledgement, and no check mark or warning; the eyes that the first
// delivery attempt puts on every post are taken off again.
func TestPeerLimitGivesNoSignOfWork(t *testing.T) {
	r := newPeerLimitRoom(t)
	r.turns(0, peerTurnLimit, humanRootTS)
	inputs := captureArrivalInputs(t, &r.gw.cfg)
	spy := &ackSpy{}
	wireAckSpy(r.companyHarness, spy)
	ts := slackTimestamp(time.Now())
	r.want(seatPost("riley", ts, humanRootTS, nil, "ollie"), "")
	r.wantWithheld(ts)
	requireArrivalInput(t, inputs, false)
	calls, replies := spy.snapshot()
	want := []ackCall{
		{"reactions.add", testChannelID, ts, ackEmojiEyes},
		{"reactions.remove", testChannelID, ts, ackEmojiEyes},
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) || len(replies) != 0 {
		t.Fatalf("reactions = %v, replies = %v, want %v and none", calls, replies, want)
	}
}

// TestPeerLimitChangesNoText: the stored event of a withheld post holds the
// bytes that Slack sent.
func TestPeerLimitChangesNoText(t *testing.T) {
	r := newPeerLimitRoom(t)
	r.turns(0, peerTurnLimit, humanRootTS)
	ev := seatPost("riley", limitTS(10), humanRootTS, nil, "ollie")
	ev.Text = "<@" + botOllie + "> *done*, see <https://example.com|the page> & `a < b` <!here>"
	r.want(ev, "")
	r.wantWithheld(ev.TS)
	got, _ := r.receipts.Get(limitOrigin(ev.TS))
	if sent := companyEnvelope(t, ev).Event; !bytes.Equal(r.receipts.receiptBody(got), sent) {
		t.Fatalf("stored event = %s, want %s", r.receipts.receiptBody(got), sent)
	}
}

// TestPeerLimitCountsAroundALatePost: a post that is handled late is measured
// with the posts of its own stretch, though they came after it, and not with
// those that came after the next human post.
func TestPeerLimitCountsAroundALatePost(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stretch, next int // turns in its own stretch, and after the human
		withheld      bool
	}{
		{"its stretch is full", peerTurnLimit, 1, true},
		{"its stretch has room", peerTurnLimit - 1, peerTurnLimit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPeerLimitRoom(t)
			known := r.gw.authors
			r.gw.authors = fakeAuthorResolver{transient: map[string]bool{"B0CASEY": true}}
			r.want(seatPost("casey", limitTS(0), humanRootTS, nil, "ollie"), "") // waits for its author
			r.gw.authors = known
			r.turns(10, tc.stretch, humanRootTS)
			r.post(limitHuman(limitTS(20), humanRootTS, "go on"))
			r.turns(30, tc.next, humanRootTS)

			r.gw.triggerDelivery(limitOrigin(limitTS(0)))
			r.wait()
			if tc.withheld {
				r.wantWithheld(limitTS(0))
			} else {
				r.wantKind(limitTS(0), wakeKindPeerInput)
			}
		})
	}
}

// TestPeerLimitRedactedHumanTurnStillResets: a human's post stays a human turn
// after an operator removed its text.
func TestPeerLimitRedactedHumanTurnStillResets(t *testing.T) {
	r := newPeerLimitRoom(t)
	r.turns(0, peerTurnLimit, humanRootTS)
	r.post(limitHuman(limitTS(10), humanRootTS, "go on"))
	human, _ := r.receipts.Get(limitOrigin(limitTS(10)))
	if err := r.receipts.redactReceiptBody(human); err != nil {
		t.Fatal(err)
	}
	r.turns(20, peerTurnLimit, humanRootTS)
	r.want(seatPost("riley", limitTS(30), humanRootTS, nil, "ollie"), "")
}
