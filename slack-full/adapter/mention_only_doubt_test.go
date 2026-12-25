package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A person's line of which a copy may stand behind a cut goes through every exit
// of the mention-only lane that follows another post. Each further copy says that
// it may be a second one, also the ones that repeat a post in place, after a hold
// or from Slack's other event for the message, and the mail about the end says
// that nobody knows (gp-df84w). Without the doubt nothing says so.
func TestMentionOnlyEveryExitMindsTheDoubt(t *testing.T) {
	refused := gcReply{http.StatusBadRequest, "no"}
	exits := []struct {
		name  string
		posts []gcReply
		polls map[string][]gcReply
		twin  bool // the message's other event takes the released claim
		min   int  // posts at least
	}{
		{name: "gc rejects it", posts: []gcReply{refused}, min: 2},
		{name: "gc rejects it and the twin goes on", posts: []gcReply{refused}, twin: true, min: 2},
		{name: "the session is closed", posts: []gcReply{{http.StatusConflict,
			`{"title":"Session State Conflict","status":409,"detail":"conflict: session is closed: gc-1","code":"session-conflict"}`}}, min: 1},
		{name: "gc has no route", posts: []gcReply{syncReceipt("r1", "no_route")}, min: 1},
		{name: "gc does not vouch for it", posts: []gcReply{syncReceipt("r1", "failed")}, min: 1 + deliveryReceiptRepostAttempts},
		{name: "held, then no route", posts: []gcReply{syncReceipt("r1", "pending")},
			polls: map[string][]gcReply{"r1": {polledReceipt("r1", "concluded", "no_route")}}, min: 1},
		{name: "held, then lost, and the recovery copy too", posts: []gcReply{syncReceipt("r1", "pending"), syncReceipt("r2", "failed")},
			polls: map[string][]gcReply{"r1": {polledReceipt("r1", "concluded", "failed")}}, min: 2},
	}
	written := time.Now().Add(-5 * time.Minute)
	for i, exit := range exits {
		for j, doubt := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, behind a cut %t", exit.name, doubt), func(t *testing.T) {
				slackStub, _ := newReactionRecordingSlackStub(t)
				withSlackAPIStub(t, slackStub)
				gc := &laneGCStub{postReplies: exit.posts, receiptReplies: exit.polls}
				srv := httptest.NewServer(gc.handler())
				t.Cleanup(srv.Close)
				clock, spy := virtualLaneClock(t), &noticeSpy{}
				cfg := laneTestConfig(t, srv.URL, &botTagAlarmCapture{})
				cfg.companyGateway = &companyGateway{cfg: cfg, sendLateNotice: spy.send, now: clock.now}
				cfg.companyGateway.cfg.companyLateLineReaders = map[string]string{"*": "second-reader"}
				lane := mentionOnlyLaneFor(cfg, "test:", nil)
				lane.person = true
				// Every run has a message of its own: the marks of a miss outlive it.
				in := mentionLine(slackTSFromTime(written.Add(-time.Duration(2*i+j)*time.Second)), "order twelve more")
				target := mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: "mayor-session"}, reason: mentionOnlyReasonBotMention, cutBefore: doubt}

				o := deliverMentionOnlyOutcomes(cfg, []mentionOnlyTarget{target}, in, lane)
				if exit.twin {
					target.cutBefore = false
					o = deliverMentionOnlyOutcomes(cfg, []mentionOnlyTarget{target}, in, lane)
				}
				retryMentionOnlyFailed(cfg, lane, o, in)
				awaitLane(t, cfg)

				posts, _ := gc.snapshot()
				if len(posts) < exit.min {
					t.Fatalf("%d posts, want %d at least", len(posts), exit.min)
				}
				for n, post := range posts {
					if strings.Contains(post.body, shownMark) != doubt {
						t.Errorf("copy %d of %d says that it may be a second one: %t, want %t", n+1, len(posts), !doubt, doubt)
					}
				}
				sent := spy.all()
				if len(sent) == 0 {
					t.Fatal("nobody was told about the end")
				}
				if strings.Contains(sent[0].Body, "Nobody can say whether it landed") != doubt {
					t.Errorf("the mail says that nobody knows: %t, want %t:\n%s", !doubt, doubt, sent[0].Body)
				}
			})
		}
	}
}

// The marks that both events of a message share keep the doubt over a further
// miss, for its session alone, and lose it when the line got through. A miss
// without a doubt is cleared as before.
func TestMentionOnlyMissKeepsTheDoubt(t *testing.T) {
	f := &mentionOnlyFailureMarks{m: make(map[string]map[string]bool)}
	f.leaveDoubt("C1", "1.0", "one") // nothing was missed yet
	if first := f.failed("C1", "1.0", "one"); !first || f.behindCut("C1", "1.0", "one") {
		t.Fatalf("first miss = %t with a doubt %t, want the first and none", first, f.behindCut("C1", "1.0", "one"))
	}
	f.leaveDoubt("C1", "1.0", "one")
	f.failed("C1", "1.0", "one")
	f.failed("C1", "1.0", "two")
	if !f.behindCut("C1", "1.0", "one") || f.behindCut("C1", "1.0", "two") || f.behindCut("C1", "2.0", "one") {
		t.Error("the doubt is not kept for its message and session alone")
	}
	if f.recovered("C1", "1.0", "one") || f.behindCut("C1", "1.0", "one") {
		t.Error("the first session got through: want its doubt gone and the sign still there for the second")
	}
	if !f.recovered("C1", "1.0", "two") {
		t.Error("the last session got through, without a doubt: want the sign cleared")
	}
}
