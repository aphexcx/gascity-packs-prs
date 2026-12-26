package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A post with no known end can have reached gc, whose tool hook then gives the
// line in a conversation on its way out. These are the cases in which that
// conversation is over before gc would be done with the post.

// leftBehind ends the first post in words of gc that do not say what became of the
// line, and given gives it in a conversation on its way out all the same. unread
// names the later posts that no turn is given.
func leftBehind(words string, unread func(post int) bool) (refuse func(int, string, string) string, given func(gc *pasteGC, now time.Time)) {
	refuse = func(n int, _, _ string) string {
		if n == 1 {
			return words
		}
		return ""
	}
	return refuse, func(gc *pasteGC, now time.Time) {
		gc.set(func() {
			gc.working, gc.leaves, gc.unread = true, now.Add(-2*time.Second), unread
			gc.toolHooks = append(gc.toolHooks, hookOutput{at: now, shown: gcToolContext(strings.TrimSpace(gc.posts[0]))})
			gc.entries[gc.sessions[0]] = []pasteEntry{} // the session has a conversation, which handoff keeps
		})
	}
}

// noAnswer is gc's own time limit, and otherWords a refusal that the adapter does not
// know: it looks for the line after both.
const (
	noAnswer   = "timeout|"
	otherWords = "words of a later gc"
)

// oneTarget is the one target of a harness's one receipt, and the receipt's status.
func (h *personRetryHarness) oneTarget(t *testing.T) (TargetDelivery, string) {
	t.Helper()
	receipts, err := h.receipts.List()
	if err != nil || len(receipts) != 1 || len(receipts[0].Targets) != 1 {
		t.Fatalf("receipts = %+v, err=%v, want one with one target", receipts, err)
	}
	for _, td := range receipts[0].Targets {
		return td, receipts[0].Status
	}
	return TargetDelivery{}, ""
}

// The next conversation works on and reads nothing. The receipt then no longer says
// that a conversation on its way out has the line, and somebody is told that it is
// not read.
func TestLineWithNoKnownEndIsToldAboutOnceTheLeavingConversationIsOver(t *testing.T) {
	later := func(post int) bool { return post > 1 }
	for i, s := range append(slices.Clone(personSurfaces), personSurfaces...) {
		words := noAnswer
		if i >= len(personSurfaces) {
			words = otherWords
		}
		t.Run(s.name+"/"+words, func(t *testing.T) {
			refuse, given := leftBehind(words, later)
			gc, srv := newPasteGC(t, refuse)
			h := openPersonSurface(t, s, gc, srv.URL)
			h.looks, h.gw.assumeRead = true, false
			mails, acks := &noticeSpy{}, &ackSpy{}
			h.watchNotices(mails, acks)
			h.sayOn(t, s, answeredLine)
			given(gc, h.now())
			h.sweepAfter(30 * time.Second)
			td, _ := h.oneTarget(t)
			if td.Detail != companyDetailLeaving || len(mails.all()) != 0 {
				t.Fatalf("on its way out: target = %+v, %d mail(s), want %s and none", td, len(mails.all()), companyDetailLeaving)
			}
			if !td.TypedAt.Equal(td.PostedAt) || !td.RefusedAt.IsZero() {
				t.Errorf("on its way out: typed at %v and refused at %v, want the time of the post, %v, and none", td.TypedAt, td.RefusedAt, td.PostedAt)
			}
			h.advance(30 * time.Second)
			gc.handoff(h.now())
			for i := 0; i < 20; i++ {
				h.sweepAfter(time.Minute)
			}
			td, status := h.oneTarget(t)
			if status == ingressStatusDelivered || td.Detail == companyDetailLeaving {
				t.Errorf("20 minutes after that conversation: status=%q detail=%q, want an open line and not that word", status, td.Detail)
			}
			if sent := mails.all(); len(sent) == 0 || strings.Contains(sent[0].Body, companyDetailLeaving) {
				t.Errorf("mails = %+v, want one, without that word", sent)
			}
		})
	}
	t.Run("mention-only", func(t *testing.T) {
		refuse, given := leftBehind(noAnswer, later)
		l := newOpenLane(t, refuse)
		in := l.line(answeredLine)
		o := l.first(in)
		given(l.gc, l.clock.now())
		o = l.goOn(o, in, 1, 30*time.Second)
		l.mustBeOpen(t, "on its way out", o)
		if sent := l.mails.all(); len(sent) != 0 {
			t.Fatalf("on its way out: mails = %+v, want none", sent)
		}
		l.clock.sleep(l.cfg, 30*time.Second)
		l.gc.handoff(l.clock.now())
		o = l.goOn(o, in, 20, time.Minute)
		l.mustBeOpen(t, "20 minutes after that conversation", o)
		if sent := l.mails.all(); len(sent) == 0 || strings.Contains(sent[0].Body, companyDetailLeaving) {
			t.Errorf("mails = %+v, want one, without that word", sent)
		}
	})
}

// A company bot's line keeps gc's last answer on record: it is not typed, and not
// posted to a conversation that began after gc was done with it. What the one that
// left did with it decides here too.
func TestBotsLineWithNoKnownEndOfALeavingConversation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers bool
		stays   time.Duration // how long the conversation goes on with the line
		posts   int
	}{
		{"answered at once", true, 30 * time.Second, 1},
		{"answered late", true, 6 * time.Minute, 1},
		{"not answered at once", false, 30 * time.Second, 2},
		{"not answered late", false, 6 * time.Minute, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refuse, given := leftBehind(noAnswer, nil)
			gc, srv := newPasteGC(t, refuse)
			h := newPersonRetryHarness(t, srv.URL, gc)
			gc.projects = t.TempDir()
			h.gw.cfg.claudeProjectsDir = gc.projects
			origin := h.say(t, answeredLine)
			h.makePeerLine(t, origin, gc)
			said := h.target(t, origin).Detail
			given(gc, h.now())
			h.sweepAfter(30 * time.Second)
			if posts, _ := gc.counts(); posts != 1 || h.status(t, origin) == ingressStatusDelivered {
				t.Fatalf("on its way out: posts=%d status=%q, want one and not delivered", posts, h.status(t, origin))
			}
			h.sweepAfter(tc.stays)
			if tc.answers {
				gc.set(func() {
					gc.ending = ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(gc.posts[0])[1]+" --body-file answer.md", slackReceipt)
				})
			}
			gc.handoff(h.now())
			gc.set(func() { gc.working = false })
			for i := 0; i < 20; i++ {
				h.sweepAfter(time.Minute)
			}
			posts, _ := gc.counts()
			if delivered := h.status(t, origin) == ingressStatusDelivered; posts != tc.posts || delivered != (tc.answers || tc.posts == 2) {
				t.Errorf("posts=%d status=%q, want %d", posts, h.status(t, origin), tc.posts)
			}
			if td := h.target(t, origin); td.Detail != "" && td.Detail != companyDetailUnknownPrefix+said {
				t.Errorf("detail = %q, want gc's last answer %q", td.Detail, said)
			}
		})
	}
}

// The same on the mention-only road.
func TestMentionOnlyBotsLineWithNoKnownEndOfALeavingConversation(t *testing.T) {
	for _, answers := range []bool{false, true} {
		t.Run(fmt.Sprintf("answers=%t", answers), func(t *testing.T) {
			refuse, given := leftBehind(noAnswer, nil)
			l := newOpenLane(t, refuse)
			l.lane.person = false
			l.gc.projects = t.TempDir()
			l.cfg.claudeProjectsDir = l.gc.projects
			in := l.line(answeredLine)
			o := l.first(in)
			given(l.gc, l.clock.now())
			o = l.goOn(o, in, 1, 30*time.Second)
			l.mustBeOpen(t, "on its way out", o)
			want := 2
			if answers {
				want = 1
				l.gc.set(func() {
					l.gc.ending = ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(l.gc.posts[0])[1]+" --body-file answer.md", slackReceipt)
				})
			}
			l.gc.handoff(l.clock.now())
			l.gc.set(func() { l.gc.working = false })
			o = l.goOn(o, in, 20, time.Minute)
			if posts, _ := l.gc.counts(); posts != want || len(o.delivered) != 1 {
				t.Errorf("posts=%d delivered=%d, want %d and 1", posts, len(o.delivered), want)
			}
		})
	}
}

// On the mention-only road gc is asked for the end of a post beside the looks. When it
// names one at last, after the conversation that had the line is over, that says
// nothing new: the one that left is still the one to ask.
func TestLateWordOfGCAboutALineOfTheLeavingConversation(t *testing.T) {
	for _, word := range []string{"", "timeout|"} {
		t.Run(fmt.Sprintf("failure=%q", word), func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			l.gc.projects = t.TempDir()
			l.cfg.claudeProjectsDir = l.gc.projects
			l.gc.typedAway(1)
			l.gc.set(func() { l.gc.silent, l.gc.leaves = func(int) bool { return true }, l.clock.now().Add(-2*time.Second) })
			in := l.line(answeredLine)
			o := l.first(in)
			l.gc.handOver(l.clock.now())
			o = l.goOn(o, in, 1, 30*time.Second)
			l.mustBeOpen(t, "on its way out", o)
			l.gc.set(func() {
				l.gc.silent = nil
				if word != "" {
					l.gc.failed["req-1"] = word
				}
				l.gc.ending = ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(l.gc.posts[0])[1]+" --body-file answer.md", slackReceipt)
			})
			l.gc.handoff(l.clock.now())
			l.gc.set(func() { l.gc.working = false })
			o = l.goOn(o, in, 20, time.Minute)
			if posts, landed := l.gc.counts(); posts != 1 || landed != 0 || len(o.delivered) != 1 {
				t.Errorf("posts=%d landed=%d delivered=%d, want 1, 0 and 1", posts, landed, len(o.delivered))
			}
		})
	}
}

// Outside company rooms the lane has no receipt. When the adapter stops while the
// line stands in the conversation on its way out, the next start knows of the line by
// the journal alone: somebody is told, unless that conversation answered it.
func TestLineOfTheLeavingConversationOverAStopOfTheAdapter(t *testing.T) {
	for _, answered := range []bool{false, true} {
		for _, dropped := range []bool{false, true} {
			t.Run(fmt.Sprintf("answered=%t/no answer to the post=%t", answered, dropped), func(t *testing.T) {
				l := newOpenLane(t, func(n int, _, _ string) string {
					if n == 1 && !dropped {
						return noAnswer
					}
					return ""
				})
				l.gc.projects = t.TempDir()
				l.cfg.claudeProjectsDir = l.gc.projects
				step, alerts := l.observed(t)
				l.gc.typedAway(1)
				l.gc.drop = func(n int) bool { return n == 1 && dropped }
				in := l.line(answeredLine)
				o := l.first(in)
				l.gc.set(func() {
					l.gc.leaves, l.gc.entries["mayor-session"] = l.clock.now().Add(-2*time.Second), []pasteEntry{}
					l.gc.toolHooks = append(l.gc.toolHooks, hookOutput{at: l.clock.now(), shown: gcToolContext(strings.TrimSpace(l.gc.posts[0]))})
				})
				o = l.goOn(o, in, 1, 2*time.Minute) // the line stood there long before the look
				step()
				l.mustBeOpen(t, "on its way out", o)

				l.cfg.draining.Store(true)
				_ = retryMentionOnlyFailed(l.cfg, l.lane, o, in)
				run := adapterRun
				adapterRun = "another run"
				defer func() { adapterRun = run }()
				step()
				if answered {
					l.gc.set(func() {
						l.gc.ending = ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(l.gc.posts[0])[1]+" --body-file answer.md", slackReceipt)
					})
				}
				l.gc.handoff(l.clock.now())
				for i := 0; i < 40; i++ {
					l.clock.mu.Lock() // it does not sleep any more
					l.clock.at = l.clock.at.Add(time.Minute)
					l.clock.mu.Unlock()
					step()
				}
				if told := len(l.mails.all()) + *alerts; (told == 0) != answered {
					t.Errorf("%d mail(s) of the lane and %d of the observer, want some only without an answer", len(l.mails.all()), *alerts)
				}
			})
		}
	}
}

// What the conversation that left did with the line decides: with an answer in Slack
// it stays settled, without one the next conversation gets it, once.
func TestLineWithNoKnownEndIsSettledByAnAnswerOfTheLeavingConversation(t *testing.T) {
	for _, answers := range []bool{false, true} {
		want := 2
		if answers {
			want = 1
		}
		leave := func(gc *pasteGC, now time.Time) {
			if answers {
				gc.set(func() {
					gc.ending = ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(gc.posts[0])[1]+" --body-file answer.md", slackReceipt)
				})
			}
			gc.handoff(now)
			gc.set(func() { gc.working = false })
		}
		for _, s := range personSurfaces {
			t.Run(fmt.Sprintf("%s/answers=%t", s.name, answers), func(t *testing.T) {
				refuse, given := leftBehind(noAnswer, nil)
				gc, srv := newPasteGC(t, refuse)
				h := openPersonSurface(t, s, gc, srv.URL)
				h.looks, h.gw.assumeRead = true, false
				gc.projects = t.TempDir()
				h.gw.cfg.claudeProjectsDir = gc.projects
				h.sayOn(t, s, answeredLine)
				given(gc, h.now())
				h.sweepAfter(30 * time.Second)
				h.advance(30 * time.Second)
				leave(gc, h.now())
				for i := 0; i < 20; i++ {
					h.sweepAfter(time.Minute)
				}
				_, status := h.oneTarget(t)
				if posts, landed := gc.counts(); posts != want || landed != want-1 || status != ingressStatusDelivered {
					t.Errorf("posts=%d landed=%d status=%q, want %d, %d and delivered", posts, landed, status, want, want-1)
				}
			})
		}
		t.Run(fmt.Sprintf("mention-only/answers=%t", answers), func(t *testing.T) {
			refuse, given := leftBehind(noAnswer, nil)
			l := newOpenLane(t, refuse)
			l.gc.projects = t.TempDir()
			l.cfg.claudeProjectsDir = l.gc.projects
			var onRecord MentionOnlyPendingTarget
			l.lane.onOpen = func(target mentionOnlyTarget) { onRecord.take(target.open) }
			in := l.line(answeredLine)
			o := l.first(in)
			given(l.gc, l.clock.now())
			o = l.goOn(o, in, 1, 30*time.Second)
			if onRecord.TypedInto != "conversation-1" || onRecord.TypedAt.IsZero() {
				t.Errorf("on record for the next start: %+v, want the conversation that has the line", onRecord)
			}
			l.clock.sleep(l.cfg, 30*time.Second)
			leave(l.gc, l.clock.now())
			o = l.goOn(o, in, 20, time.Minute)
			if posts, landed := l.gc.counts(); posts != want || landed != want-1 || len(o.delivered) != 1 {
				t.Errorf("posts=%d landed=%d delivered=%d, want %d, %d and 1", posts, landed, len(o.delivered), want, want-1)
			}
			if !answers && onRecord.TypedInto != "" {
				t.Errorf("on record after the next post: %+v, want nothing of the post before", onRecord)
			}
		})
	}
}
