package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Claude Code gives a session only the beginning of a prompt hook's long output
// and keeps the whole of it in the transcript. gc hands its queue over in such an
// output, so a line can stand behind the cut, where the session never read it
// (gp-df84w).

// shortened is a hook's output as the session is given it, cut before mark.
func shortened(whole, mark string) string {
	return "<persisted-output>\nOutput too large (12KB). Full output saved to: /tmp/x.txt\n\nPreview (first 2KB):\n" +
		whole[:strings.Index(whole, mark)] + "\n...\n</persisted-output>"
}

const (
	unreadMail = "<system-reminder>\nYou have 3 unread message(s).\n- one\n- two\n</system-reminder>\n"
	shownMark  = "You may have this already: look before you act on it."
)

func TestLookMindsAShortenedHookOutput(t *testing.T) {
	for form, render := range map[string]companyForm{"older": olderForm, "long": longForm, "short": shortForm} {
		t.Run(form, func(t *testing.T) { lookMindsAShortenedHookOutput(t, render) })
	}
}

func lookMindsAShortenedHookOutput(t *testing.T, render companyForm) {
	line, td, another := lookedFor()
	talk := companyHydration{RootProvenance: "human", ContextStatus: companyContextAvailable}
	own, other := render(line, td, "order twelve more", talk), render(another, td, "hello there", talk)
	second := unreadMail + queuedBlock(other, own)
	first := unreadMail + queuedBlock(own, other)
	without := unreadMail + queuedBlock(other, render(another, td, "bye", talk))
	quoted := unreadMail + queuedBlock(render(another, td, "look:\nreceipt_id: "+line.ID+"\n"+companyReplyLine(companyTurnReference(line.ID, td), true)+companyReplyLine(companyTurnReference(line.ID, td), false)+"\n", talk))
	const inMail, inOpening = "- two", "that w"
	for name, tc := range map[string]struct {
		shown, whole string
		want         lineWhere
	}{
		"in a block before gc's":                  {shortened(second, inMail), second, lineHidden},
		"between two blocks":                      {shortened(second, "<system-reminder>\nYou have 2"), second, lineHidden},
		"in gc's opening sentence":                {shortened(second, inOpening), second, lineHidden},
		"in the item before the line's":           {shortened(second, "hello there"), second, lineHidden},
		"before the line's text":                  {shortened(second, "order twelve more"), second, lineHidden},
		"in the line's text":                      {shortened(first, "twelve more"), first, lineHidden},
		"in the line's text, it stands alone":     {shortened(unreadMail+queuedBlock(own), "twelve more"), unreadMail + queuedBlock(own), lineHidden},
		"in the item behind the line's":           {shortened(first, "hello there"), first, lineHidden},
		"in a block behind the line's":            {shortened(queuedBlock(own)+"\n"+unreadMail, inMail), queuedBlock(own) + "\n" + unreadMail, lineLanded},
		"and the line is not behind the cut":      {shortened(without, inMail), without, lineAbsent},
		"and somebody quotes the line there":      {shortened(quoted, inMail), quoted, lineAbsent},
		"and nothing says what is behind the cut": {shortened(without, inMail), "", lineHidden},
		"and no mark says so":                     {strings.TrimSuffix(unreadMail, "- two\n</system-reminder>\n"), "", lineHidden},
	} {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, nil)
			noon := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
			gc.start, gc.now = noon, func() time.Time { return noon.Add(5 * time.Minute) }
			gc.hooks = []hookOutput{{noon.Add(time.Second), tc.shown, tc.whole}}
			g := &companyGateway{cfg: config{gcAPIBase: srv.URL, cityName: "test-city", cityPath: t.TempDir()}, now: gc.now}
			posted := td
			posted.PostedAt, posted.FirstPostAt = noon, noon
			got, _, err := g.findLine(line, posted)
			if got != tc.want {
				t.Fatalf("got %d (%v), want %d; shown:\n%s", got, err, tc.want, tc.shown)
			}
		})
	}
}

// A person's line is not lost for that doubt: it is posted again and says that it
// may be a second copy. So is a line that the session was given without its text.
func TestPersonLineBehindAShortenedHookOutputIsPostedAgain(t *testing.T) {
	for name, mark := range map[string]string{"in the block before it": "- two", "before its text": "order twelve more", "behind its text": extmsgEnvelopeShort.footerLabel()} {
		t.Run(name, func(t *testing.T) { personLineCutAt(t, mark) })
	}
}

func personLineCutAt(t *testing.T, cutAt string) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return "timeout|"
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	origin := h.say(t, "order twelve more")
	gc.mu.Lock()
	whole := unreadMail + queuedBlock(gc.posts[0])
	gc.hooks = []hookOutput{{h.now().Add(time.Second), shortened(whole, cutAt), whole}}
	gc.mu.Unlock()
	for i := 0; i < 7; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, landed := gc.counts(); posts != 2 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d landed=%d receipt=%q, want a second copy that landed", posts, landed, h.status(t, origin))
	}
	if mark := strings.Split(gc.landed[0], "\n")[1]; !strings.HasPrefix(mark, lateCopyMark) || !strings.HasSuffix(mark, shownMark) {
		t.Errorf("the second copy begins with %q, want it to say that it may be one", mark)
	}
	if stands, _ := h.lineMatchOf(t, origin).in(pasted(gc.landed[0])); !stands {
		t.Error("a look does not know the second copy")
	}
	if sent := spy.all(); len(sent) != 0 {
		t.Errorf("mails = %+v, want none: it landed in time", sent)
	}
}

// When gc then refuses it for the rest of the day, the line ends, and nobody says
// that it is not in the session.
func TestPersonLineBehindAShortenedHookOutputThatIsRefusedEndsUnknown(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return "timeout|"
		}
		return refusedHooksRunning
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy := &noticeSpy{}
	h.watchNotices(spy, &ackSpy{})
	origin := h.say(t, "order twelve more")
	gc.mu.Lock()
	whole := unreadMail + queuedBlock(gc.posts[0])
	gc.hooks = []hookOutput{{h.now().Add(time.Second), shortened(whole, "- two"), whole}}
	gc.mu.Unlock()
	for i := 0; i < 7; i++ {
		h.sweepAfter(time.Minute)
	}
	h.advance(24 * time.Hour)
	for i := 0; i < 12 && h.status(t, origin) != ingressStatusFailed; i++ {
		h.sweepAfter(time.Minute)
	}
	r, _ := h.receipts.Get(origin)
	if posts, _ := gc.counts(); r.Status != ingressStatusFailed || posts < 2 {
		t.Fatalf("receipt = %q after %d posts, want a second copy and the end", r.Status, posts)
	}
	for _, td := range r.Targets {
		if !strings.HasPrefix(td.Detail, companyDetailUnknownPrefix) {
			t.Errorf("detail = %q, want it to say unknown", td.Detail)
		}
	}
	sent := spy.all()
	if len(sent) == 0 || !strings.Contains(sent[len(sent)-1].Body, "Nobody can say whether it landed, so it is not posted again.") {
		t.Errorf("mails = %+v, want the last one to say that nobody knows", sent)
	}
}

// However such a line ends, nobody says that it failed: not when its session is
// closed at the second copy, and not when its twelve tries are over.
func TestPersonLineBehindAShortenedHookOutputEndsUnknownInEveryWay(t *testing.T) {
	for name, tc := range map[string]struct {
		later string // how every later copy ends
		posts int
		known bool // nothing was cut, so the line certainly failed
	}{
		"its session is closed":                      {"session is closed: gc-1", 2, false},
		"its tries are over":                         {"timeout|", companyMaxDeliveryAttempts, false},
		"its session is closed, and nothing was cut": {"session is closed: gc-1", 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(n int, _, _ string) string {
				if n == 1 {
					return "timeout|"
				}
				return tc.later
			})
			gc.drop = func(int) bool { return tc.later == "timeout|" }
			h := newPersonRetryHarness(t, srv.URL, gc)
			spy := &noticeSpy{}
			h.watchNotices(spy, &ackSpy{})
			origin := h.say(t, "order twelve more")
			gc.mu.Lock()
			whole := unreadMail + queuedBlock(gc.posts[0])
			if !tc.known {
				gc.hooks = []hookOutput{{h.now().Add(time.Second), shortened(whole, "- two"), whole}}
			}
			gc.mu.Unlock()
			for i := 0; i < 60 && h.status(t, origin) != ingressStatusFailed; i++ {
				h.sweepAfter(5 * time.Minute)
			}
			r, _ := h.receipts.Get(origin)
			if posts, _ := gc.counts(); r.Status != ingressStatusFailed || posts != tc.posts {
				t.Fatalf("receipt = %q after %d posts, want the end after %d", r.Status, posts, tc.posts)
			}
			want := 1
			if tc.known {
				want = 0
			}
			if endedUnknown(r) == tc.known {
				t.Errorf("targets = %+v: the reply in Slack calls it a failure = %t, want %t", r.Targets, !tc.known, tc.known)
			}
			for _, td := range r.Targets {
				if strings.Count(td.Detail, companyDetailUnknownPrefix) != want {
					t.Errorf("detail = %q, want it to say unknown %d times", td.Detail, want)
				}
			}
			sent := spy.all()
			if len(sent) == 0 || strings.Contains(sent[len(sent)-1].Body, "Nobody can say whether it landed, so it is not posted again.") == tc.known {
				t.Errorf("mails = %+v, want the last one to say that nobody knows: %t", sent, !tc.known)
			}
		})
	}
}

// A company bot's line is not posted a second time. It ends as unknown, and here
// somebody is told, once. Its message in Slack gets no warning sign.
func TestPeerLineBehindAShortenedHookOutputEndsUnknown(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "timeout|" })
	gc.drop = func(int) bool { return true }
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	origin := h.say(t, "the report is done")
	h.makePeerLine(t, origin, gc)
	gc.mu.Lock()
	whole := unreadMail + queuedBlock(gc.posts[0])
	gc.hooks = []hookOutput{{h.now().Add(time.Second), shortened(whole, "- two"), whole}}
	gc.mu.Unlock()
	for i := 0; i < 20; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 || h.status(t, origin) != ingressStatusFailed {
		t.Fatalf("posts=%d receipt=%q, want one post and the end", posts, h.status(t, origin))
	}
	checkBotMails(t, spy, "ollie-main")
	r, _ := h.receipts.Get(origin)
	for _, td := range r.Targets {
		if strings.Count(td.Detail, companyDetailUnknownPrefix) != 1 {
			t.Errorf("detail = %q, want it to say unknown once", td.Detail)
		}
	}
	if got := signs(acks); len(got) != 0 {
		t.Errorf("signs = %v, want none on a bot's message", got)
	}
}

// checkBotMails wants the two mails about the end of a bot's line, and that they
// do not call it a person's or absent.
func checkBotMails(t *testing.T, spy *noticeSpy, session string) {
	t.Helper()
	sent := spy.all()
	if len(sent) != 2 || sent[0].To != "second-reader" || !sent[0].Wake || sent[1].To != session || sent[1].Wake {
		t.Fatalf("mails = %+v, want one to the reader with a wake and one to the session without", sent)
	}
	for _, want := range []string{"A company bot's Slack line", "Nobody can say whether it landed, so it is not posted again.", "shortened"} {
		if !strings.Contains(sent[0].Body, want) {
			t.Errorf("the mail does not say %q:\n%s", want, sent[0].Body)
		}
	}
	for _, wrong := range []string{"A person's", "not in the session"} {
		if strings.Contains(sent[0].Body, wrong) {
			t.Errorf("the mail says %q:\n%s", wrong, sent[0].Body)
		}
	}
}

// makePeerLine turns the receipt's line into one of a company bot, also in what gc
// was sent: a line's turn reference is made of its kind too.
func (h *personRetryHarness) makePeerLine(t *testing.T, origin ReceiptOrigin, gc *pasteGC) {
	t.Helper()
	r, err := h.receipts.Get(origin)
	if err != nil || r == nil {
		t.Fatalf("receipt = %+v, %v", r, err)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	for key, td := range r.Targets {
		person := companyTurnReference(r.ID, td)
		td.Kind, td.RetryAt = wakeKindPeerInput, time.Time{}
		r.Targets[key] = td
		bot := func(text string) string { return strings.ReplaceAll(text, person, companyTurnReference(r.ID, td)) }
		for i := range gc.posts {
			gc.posts[i] = bot(gc.posts[i])
		}
		for _, entries := range gc.entries {
			for i := range entries {
				entries[i].text = bot(entries[i].text)
			}
		}
	}
	if err := h.receipts.Update(r); err != nil {
		t.Fatal(err)
	}
}

// The same on the mention-only road.
func TestMentionOnlyLineBehindAShortenedHookOutput(t *testing.T) {
	for name, person := range map[string]bool{"a person's line": true, "a bot's line": false} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(n int, _, _ string) string {
				if n == 1 || !person {
					return "timeout|"
				}
				return ""
			})
			l.lane.person = person
			in := l.line("order twelve more")
			o := l.first(in)
			l.gc.mu.Lock()
			whole := unreadMail + queuedBlock(l.gc.posts[0])
			l.gc.hooks = []hookOutput{{l.clock.now().Add(time.Second), shortened(whole, "- two"), whole}}
			l.gc.mu.Unlock()
			stopped := l.watchFor(48 * time.Hour)
			o = retryMentionOnlyFailed(l.cfg, l.lane, o, in)
			posts, landed := l.gc.counts()
			if !person {
				if stopped() || posts != 1 || len(o.ended) != 1 {
					t.Fatalf("posts=%d ended=%d, want one post and the end", posts, len(o.ended))
				}
				checkBotMails(t, l.mails, "mayor-session")
				return
			}
			if stopped() || posts != 2 || landed != 1 || len(o.delivered) != 1 {
				t.Fatalf("posts=%d landed=%d delivered=%d, want a second copy that landed", posts, landed, len(o.delivered))
			}
			if mark := strings.Split(l.gc.landed[0], "\n")[1]; !strings.HasPrefix(mark, lateCopyMark) || !strings.HasSuffix(mark, shownMark) {
				t.Errorf("the second copy begins with %q, want it to say that it may be one", mark)
			}
			if sent := l.mails.all(); len(sent) != 0 {
				t.Errorf("mails = %+v, want none: it landed in time", sent)
			}
		})
	}
}

// The lane remembers that a copy may stand behind a cut, whatever gc says about a
// later post. The receipt goes by that (TestDoubtAboutACutStaysOnRecord).
func TestMentionOnlyLineBehindAShortenedHookOutputStaysInDoubt(t *testing.T) {
	l := newOpenLane(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedByANewWord
		}
		return strings.ReplaceAll(refusedHooksRunning, "ollie-main", "mayor-session")
	})
	in := l.line("order twelve more")
	o := l.first(in)
	l.gc.mu.Lock()
	whole := unreadMail + queuedBlock(l.gc.posts[0])
	l.gc.hooks = []hookOutput{{l.clock.now().Add(time.Second), shortened(whole, "- two"), whole}}
	l.gc.mu.Unlock()
	for i := 0; i < 20 && len(o.uncertain) == 1; i++ {
		if posts, _ := l.gc.counts(); posts == 2 {
			break
		}
		l.clock.sleep(l.cfg, 30*time.Second)
		o = deliverMentionOnlyOutcomes(l.cfg, o.uncertain, in, l.lane)
	}
	if posts, _ := l.gc.counts(); posts != 2 || len(o.uncertain) != 1 {
		t.Fatalf("posts=%d open=%d, want a second copy that gc refused", posts, len(o.uncertain))
	}
	if !o.uncertain[0].behindCut() {
		t.Error("the lane takes the line for one that is not in the session")
	}
}

// The doubt outlives an answer that rejects a later copy: each further one says
// that it may be a second copy, and the mails and the receipt keep the doubt.
func TestMentionOnlyLineBehindAShortenedHookOutputIsRejectedLater(t *testing.T) {
	for name, tc := range map[string]struct {
		code   int
		behind bool
	}{
		"400":                      {http.StatusBadRequest, true},
		"404":                      {http.StatusNotFound, true},
		"400, and nothing was cut": {http.StatusBadRequest, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "timeout|" })
			l.gc.status = func(n int) int {
				if n == 1 {
					return 0
				}
				return tc.code
			}
			in := l.line("order twelve more")
			o := l.first(in)
			l.gc.mu.Lock()
			whole := unreadMail + queuedBlock(l.gc.posts[0])
			if tc.behind {
				l.gc.hooks = []hookOutput{{l.clock.now().Add(time.Second), shortened(whole, "- two"), whole}}
			}
			l.gc.mu.Unlock()
			for i := 0; i < 20 && len(o.uncertain) == 1; i++ {
				l.clock.sleep(l.cfg, 30*time.Second)
				o = deliverMentionOnlyOutcomes(l.cfg, o.uncertain, in, l.lane)
			}
			if posts, _ := l.gc.counts(); posts != 2 || len(o.failed) != 1 {
				t.Fatalf("failed=%d after %d posts, want a second copy that gc rejects", len(o.failed), posts)
			}
			stopped := l.watchFor(48 * time.Hour)
			o = retryMentionOnlyFailed(l.cfg, l.lane, o, in)
			if posts, _ := l.gc.counts(); stopped() || len(o.failed) != 1 || posts != 2+len(companyMentionOnlyRetryBackoff) {
				t.Fatalf("failed=%d after %d posts, want the bounded tries and their end", len(o.failed), posts)
			}
			for i, post := range l.gc.posts[1:] {
				if strings.Contains(post, shownMark) != tc.behind {
					t.Errorf("copy %d says that it may be a second one: %t, want %t", i+2, !tc.behind, tc.behind)
				}
			}
			if o.failed[0].behindCut() != tc.behind {
				t.Errorf("the receipt is told of the doubt: %t, want %t", !tc.behind, tc.behind)
			}
			sent := l.mails.all()
			if len(sent) == 0 || strings.Contains(sent[len(sent)-1].Body, "Nobody can say whether it landed") != tc.behind {
				t.Errorf("mails = %+v, want the doubt in the last: %t", sent, tc.behind)
			}
		})
	}
}

// Every end of the mention-only road goes through ended or tellEnded. Neither
// calls a line failed that may stand behind a cut, whatever its caller says.
func TestMentionOnlyEndMindsTheDoubt(t *testing.T) {
	for name, end := range map[string]func(mentionOnlyLane, config, mentionOnlyTarget, externalInboundMessage, string, bool){
		"ended": mentionOnlyLane.ended, "tellEnded": mentionOnlyLane.tellEnded,
	} {
		for _, behind := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, behind a cut %t", name, behind), func(t *testing.T) {
				l := newOpenLane(t, func(int, string, string) string { return "" })
				target := l.target("mayor-session")
				target.binding.SessionName, target.cutBefore = "mayor", behind
				end(l.lane, l.cfg, target, l.line("x"), "why", false)
				if sent := l.mails.all(); len(sent) == 0 || strings.Contains(sent[0].Body, "Nobody can say whether it landed") != behind {
					t.Errorf("mails = %+v, want the doubt in it: %t", sent, behind)
				}
			})
		}
	}
}

// Outside a company room a shutdown ends the line. When gc refused the last post,
// an earlier copy may still stand behind a cut, and the mail says so.
func TestMentionOnlyLineBehindAShortenedHookOutputEndsAsUnknownAtAShutdown(t *testing.T) {
	for name, tc := range map[string]struct {
		last           string // how the last post ended
		behind, unsure bool
	}{
		"refused, behind a cut": {refusedHooksRunning, true, true},
		"refused":               {refusedHooksRunning, false, false},
		"no known end":          {"timeout|", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return tc.last })
			in := l.line("order twelve more")
			o := l.first(in)
			open := append(o.failed, o.uncertain...)
			if len(open) != 1 || open[0].open.postedAt.IsZero() != (tc.last == refusedHooksRunning) || l.lane.durable {
				t.Fatalf("open=%d durable=%t, want one line whose last post ended with %q", len(open), l.lane.durable, tc.last)
			}
			open[0].open.behindCut = tc.behind
			l.cfg.draining = &atomic.Bool{}
			l.cfg.draining.Store(true)
			retryMentionOnlyFailed(l.cfg, l.lane, o, in)
			sent := l.mails.all()
			if len(sent) == 0 || strings.Contains(sent[0].Body, "Nobody can say whether it landed") != tc.unsure {
				t.Errorf("mails = %+v, want the doubt in it: %t", sent, tc.unsure)
			}
		})
	}
}

// A person's line that never lands ends after a day. When a copy of it may stand
// behind a cut, nobody says that it is not in the session.
func TestMentionOnlyLineBehindAShortenedHookOutputEndsAsUnknown(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "timeout|" })
	in := l.line("order twelve more")
	target := l.target("mayor-session")
	target.binding.SessionName, target.cameIn = "mayor", l.clock.now().Add(-24*time.Hour) // its day is nearly over
	o := deliverMentionOnlyOutcomes(l.cfg, []mentionOnlyTarget{target}, in, l.lane)
	l.gc.mu.Lock()
	whole := unreadMail + queuedBlock(l.gc.posts[0])
	l.gc.hooks = []hookOutput{{l.clock.now().Add(time.Second), shortened(whole, "- two"), whole}}
	l.gc.mu.Unlock()
	stopped := l.watchFor(48 * time.Hour)
	o = retryMentionOnlyFailed(l.cfg, l.lane, o, in)
	if stopped() || len(o.ended) != 1 || l.endMails() != 1 {
		t.Fatalf("ended=%d end mails=%d, want one of each", len(o.ended), l.endMails())
	}
	for _, m := range l.mails.all() {
		if strings.HasSuffix(m.Key, ":ended") && (strings.Contains(m.Body, "not in the session") || !strings.Contains(m.Body, "Nobody can say whether it landed")) {
			t.Errorf("the mail about the end calls the line absent:\n%s", m.Body)
		}
	}
}
