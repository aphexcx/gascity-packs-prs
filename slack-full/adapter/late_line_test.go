package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	lateLineText = "please restart the example service"
	lateLineLead = "LATE COPY, not a new message. It was written at "
)

// lateLineRoads are the roads by which a line that waited reaches a session,
// except the company rooms and the mention-only lane. Each posts one line
// written at ts and returns the text the session got.
var lateLineRoads = map[string]func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string{
	"a direct message": func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string {
		raw, err := json.Marshal(slackMessageEvent{Type: "message", Channel: "D1", ChannelType: "im", User: "U1", TS: ts, Text: lateLineText})
		if err != nil {
			t.Fatal(err)
		}
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", EventID: "Ev1", Event: raw}, func() {})
		return onlyInbound(t, gc)
	},
	"an alias leg": func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string {
		aliases := newTestHandleAliasRegistry(t)
		if err := aliases.Set("mayor", "session-1"); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(slackMessageEvent{Type: "message", Channel: "C1", User: "U1", TS: ts, Text: "@mayor " + lateLineText})
		if err != nil {
			t.Fatal(err)
		}
		processSlackEvent(cfg, aliases, nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", EventID: "Ev1", Event: raw}, func() {})
		waitFor(t, "the alias copy", func() bool { return len(gc.snapshotSessionMessages()) == 1 })
		return gc.snapshotSessionMessages()[0]
	},
	"a buffered line": func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string {
		p := testPending("C1", ts, lateLineText)
		p.body = lateLineText
		if err := deliverCoalescedBatch(cfg, "C1", []pendingChannelInbound{p}); err != nil {
			t.Fatal(err)
		}
		return onlyInbound(t, gc)
	},
	"a line of an older spool": func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string {
		if err := deliverCoalescedBatch(cfg, "C1", []pendingChannelInbound{testPending("C1", ts, lateLineText)}); err != nil {
			t.Fatal(err)
		}
		return onlyInbound(t, gc)
	},
	"a held line": func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string {
		p := testPending("C1", ts, lateLineText)
		p.body = lateLineText
		return sendHeld(t, cfg, gc, func(r *inboundRecovery) error { return r.hold(p, deliveryReceipt{}, false) })
	},
	"a held rendered line": func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string {
		return sendHeld(t, cfg, gc, func(r *inboundRecovery) error {
			return r.hold(testPending("C1", ts, lateLineText), deliveryReceipt{}, true)
		})
	},
	"a held alias copy": func(t *testing.T, cfg config, gc *gcRouterStub, ts string) string {
		sendHeld(t, cfg, gc, func(r *inboundRecovery) error {
			msg := testPending("C1", ts, lateLineText).inbound
			return r.holdAlias(msg, "session-1", "", renderAliasDispatch(cfg, msg, "mayor"), deliveryReceipt{})
		})
		if got := gc.snapshotSessionMessages(); len(got) == 1 {
			return got[0]
		}
		t.Fatalf("copies to the session = %q, want one", gc.snapshotSessionMessages())
		return ""
	},
}

func onlyInbound(t *testing.T, gc *gcRouterStub) string {
	t.Helper()
	got := gc.snapshotInbounds()
	if len(got) != 1 {
		t.Fatalf("copies to the channel = %+v, want one", got)
	}
	return got[0].Text
}

// sendHeld holds a line and makes the hold loop post it once.
func sendHeld(t *testing.T, cfg config, gc *gcRouterStub, hold func(*inboundRecovery) error) string {
	t.Helper()
	r := cfg.inboundRecovery
	now := time.Now()
	r.now = func() time.Time { return now }
	if err := hold(r); err != nil {
		t.Fatal(err)
	}
	now = now.Add(20 * time.Second)
	r.tick(false)
	if got := gc.snapshotInbounds(); len(got) == 1 {
		return got[0].Text
	}
	return ""
}

func lateLineConfig(t *testing.T, mode string) (config, *gcRouterStub) {
	t.Helper()
	gc := &gcRouterStub{}
	srv := httptest.NewServer(gc.handler())
	t.Cleanup(srv.Close)
	cfg := recoveryTestConfig(t, srv.URL)
	cfg.injectionMode = mode
	cfg.reminderTextBudget = defaultReminderTextBudget
	if err := installInboundRecovery(&cfg); err != nil {
		t.Fatal(err)
	}
	return cfg, gc
}

// An order that waited must not pass for a new one (gp-57rt3): before its text
// a late copy says when it was written, how long ago that is, and that it is
// not new. A line that arrives at once carries nothing.
func TestALateLineSaysWhenItWasWritten(t *testing.T) {
	for road, post := range lateLineRoads {
		for _, mode := range []string{"full", "minimal"} {
			t.Run(road+"/"+mode, func(t *testing.T) {
				written := time.Now().Add(-26 * time.Minute).UTC().Truncate(time.Microsecond)
				cfg, gc := lateLineConfig(t, mode)
				got := post(t, cfg, gc, slackTSFromTime(written))
				mark := lateLineLead + written.Format(time.RFC3339) + ", more than 10 minutes ago. Check whether it still holds before you act on it.\n"
				if strings.Count(got, lateLineLead) != 1 || !strings.Contains(got, mark) {
					t.Errorf("late copy = %q, want the mark %q once", got, mark)
				} else if strings.Index(got, mark) > strings.Index(got, lateLineText) {
					t.Errorf("late copy = %q, want the mark before the line's text", got)
				}
				cfg, gc = lateLineConfig(t, mode)
				if got := post(t, cfg, gc, slackTSFromTime(time.Now().Add(-time.Minute))); strings.Contains(got, lateLineLead) || !strings.Contains(got, lateLineText) {
					t.Errorf("copy a minute old = %q, want it unmarked", got)
				}
			})
		}
	}
}

// A reply in a long thread is put together a second time when the text budget
// has no room for the thread's first message. That text is a late copy too.
func TestALateReplyKeepsItsMarkWhenTheBudgetDropsTheParent(t *testing.T) {
	for age, marks := range map[time.Duration]int{26 * time.Minute: 1, 2 * time.Minute: 0} {
		e := newChannelContextE2E(t)
		e.cfg.reminderTextBudget = 1500
		start := time.Now().Add(-age)
		at := func(second int) string { return slackTSFromTime(start.Add(time.Duration(second) * time.Second)) }
		root := at(1)
		e.post(at(0), "", "U_BOB", "morning")
		e.replies = []slackThreadMessage{{User: "U_ALICE", Text: "the plan", TS: root}}
		e.post(root, "", "U_ALICE", "the plan")
		for i := 0; i < 10; i++ {
			e.post(at(10+i), root, "U_BOB", strings.Repeat("a long reply line ", 12))
		}
		e.marks.set("s-main", companySessionContextRead{SessionKey: "k2", Epoch: "2"}) // a new conversation: the thread is quoted again
		got := e.post(at(50), root, "U_BOB", lateLineText)
		if !strings.HasPrefix(got, "[reply in thread "+root+"; parent @U_ALICE") {
			t.Fatalf("the thread's first message is not in the anchor, so the text was not put together twice:\n%s", got)
		}
		if strings.Count(got, lateLineLead) != marks || marks == 1 && strings.Index(got, lateLineLead) > strings.Index(got, lateLineText) {
			t.Errorf("a reply written %s ago carries %d marks, want %d, before its text:\n%s", age, strings.Count(got, lateLineLead), marks, got)
		}
	}
}

// In a digest each late line carries its own mark, and a line that is new does
// not. A reaction is no line: it waits for the next real one by design.
func TestADigestMarksEachLateLine(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		t.Run(mode, func(t *testing.T) {
			cfg, gc := lateLineConfig(t, mode)
			late := testPending("C1", slackTSFromTime(time.Now().Add(-26*time.Minute)), "the late line")
			reaction := testPending("C1", slackTSFromTime(time.Now().Add(-25*time.Minute)), "an old reaction")
			reaction.reaction = true
			fresh := testPending("C1", slackTSFromTime(time.Now()), "the new line")
			batch := []pendingChannelInbound{late, reaction, fresh}
			if err := deliverCoalescedBatch(cfg, "C1", batch); err != nil {
				t.Fatal(err)
			}
			got := onlyInbound(t, gc)
			mark := strings.Index(got, lateLineLead)
			if strings.Count(got, lateLineLead) != 1 || mark > strings.Index(got, "the late line") {
				t.Fatalf("digest = %q, want one mark, before the late line", got)
			}
			if _, rest, _ := strings.Cut(got[mark:], "\n"); lineDigest(got) != ingestionDigest(got[:mark]+rest) {
				t.Errorf("the digest counts the mark in %q", got)
			}
			if batch[0].inbound.Text != "the late line" {
				t.Fatalf("the buffered line became %q: a later try would mark it twice", batch[0].inbound.Text)
			}
		})
	}
}

// gc finishes its own stuck paste only when the next post has the same text.
// So the mark of a line that is posted every half minute changes rarely, and
// each of its words is still true when that copy lands later.
func TestTheLateMarkRarelyChangesBetweenTries(t *testing.T) {
	written := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	texts, company := map[string]bool{}, map[string]bool{}
	for age := time.Duration(0); age <= 30*time.Minute; age += 30 * time.Second {
		texts[markLateLine(slackTSFromTime(written), lateLineText, written.Add(age))] = true
		if age >= lateLineAge {
			company[markLateCopy(slackTSFromTime(written), lateLineText, true, false, written.Add(age))] = true
		}
	}
	if len(texts) != 4 {
		t.Fatalf("%d texts in half an hour, want 4: no mark, then 3, 10 and 30 minutes", len(texts))
	}
	if len(company) != 3 {
		t.Fatalf("%d late texts of a company line in half an hour, want 3: 3, 10 and 30 minutes", len(company))
	}
	for text := range company {
		if !texts[text] {
			t.Errorf("a company line says %q, in other words than every other late line", text)
		}
	}
	for age, want := range map[time.Duration]string{
		3*time.Minute - time.Second: "",
		3 * time.Minute:             "3 minutes",
		29 * time.Minute:            "10 minutes",
		59 * time.Minute:            "30 minutes",
		time.Hour:                   "1 hour",
		47 * time.Hour:              "47 hours",
		50 * time.Hour:              "2 days",
	} {
		got := markLateLine(slackTSFromTime(written), lateLineText, written.Add(age))
		if want == "" && got != lateLineText || want != "" && !strings.Contains(got, ", more than "+want+" ago. ") {
			t.Errorf("after %s: %q, want %q", age, got, want)
		}
	}
	twice := markLateLine(slackTSFromTime(written), markLateLine(slackTSFromTime(written), lateLineText, written.Add(4*time.Minute)), written.Add(2*time.Hour))
	if twice != markLateLine(slackTSFromTime(written), lateLineText, written.Add(2*time.Hour)) {
		t.Errorf("a marked line marked again = %q, want the old mark replaced", twice)
	}
}

// Whatever mark the adapter puts before a line, a copy with it is the same line.
func TestEveryMarkTheAdapterWritesIsKnown(t *testing.T) {
	written := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ts, body := slackTSFromTime(written), "<system-reminder>\n"+lateLineText+"\n</system-reminder>"
	for _, age := range []time.Duration{3 * time.Minute, 10 * time.Minute, time.Hour, 5 * time.Hour, 72 * time.Hour} {
		for name, copy := range map[string]string{
			"late": markLateLine(ts, body, written.Add(age)), "a second copy": markLateCopy(ts, body, true, true, written.Add(age)),
			"a carried copy": markSecondCopy(ts, body, written.Add(age)), "a young carried copy": markSecondCopy(ts, body, written.Add(age/100)),
		} {
			if copy == body || lineDigest(copy) != lineDigest(body) {
				t.Errorf("%s after %s: the mark counts in %q", name, age, copy)
			}
		}
	}
	unknown := inboundRecoveryEntry{Inbound: testPending("C1", "1.000001", lateLineText).inbound, DeadLetteredAt: written}.markLate(written.Add(time.Hour))
	if got := unknown.Inbound.Text; got == lateLineText || lineDigest(got) != lineDigest(lateLineText) {
		t.Errorf("a line that nobody can date: the mark counts in %q", got)
	}
	// A digest can be posted again as a whole: the mark is renewed where it stands.
	digest := func(age time.Duration) string {
		return "[2 messages]\n\n[" + ts + "] Example: " + markLateLine(ts, lateLineText, written.Add(age)) + "\n\n[1.000001] Example: another"
	}
	if got := markLateLine(ts, digest(5*time.Minute), written.Add(2*time.Hour)); got != digest(2*time.Hour) {
		t.Errorf("a digest marked again = %q", got)
	}
}

// The mark stands between what comes before a line and the line itself. What the
// line begins with, or that it is only a file, does not make its late copy another
// line (gp-xfnj3): else a copy that landed is posted again and called lost.
func TestALateLineIsTheSameLineWhateverItBeginsWith(t *testing.T) {
	written := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ts, now := slackTSFromTime(written), written.Add(5*time.Minute)
	lead, _ := lateMark(written, now, lateLineAdvice)
	_, addressed := parseHandlePrefix("@mayor \n\nplease restart", "@")
	if addressed != "\n\nplease restart" {
		t.Fatalf("the line's own text = %q, want it to begin with the blank line", addressed)
	}
	for name, p := range map[string]channelReminderParts{
		"a blank line first":             {body: addressed},
		"many blank lines first":         {body: "\n\n\n\nplease restart"},
		"a blank line first, and a file": {body: addressed, files: "a file"},
		"a file alone":                   {files: "a file"},
		"blanks and a file":              {body: " \n ", files: "a file"},
		"text and a file":                {body: "please restart", files: "a file"},
		"somebody else's mark, a file":   {body: strings.TrimSuffix(markLateLine(slackTSFromTime(written.Add(-time.Hour)), "", now), "\n"), files: "a file"},
	} {
		for _, before := range []channelReminderParts{{}, {anchor: "[reply in thread 1.000001]"}, {preamble: "an earlier message\n"}} {
			for _, peers := range []string{"", "a peer's line"} {
				post := func(body string) string {
					text, _, _, _, _ := composeChannelReminderText(channelReminderParts{anchor: before.anchor, preamble: before.preamble, body: body, files: p.files, ts: ts, channelID: "C1"}, peers, "", 0)
					return text
				}
				first, late := post(p.body), post(markLateLine(ts, p.body, now))
				if strings.Count(late, lead) != 1 || lineDigest(late) != lineDigest(first) {
					t.Errorf("%s, behind %q %q %q: the late copy %q is another line than %q", name, peers, before.anchor, before.preamble, late, first)
				}
				// The hold loop marks the whole text of a line that is ready to post.
				if held := markLateLine(ts, first, now); lineDigest(held) != lineDigest(first) {
					t.Errorf("%s, held, behind %q %q %q: %q is another line than %q", name, peers, before.anchor, before.preamble, held, first)
				}
			}
		}
	}
	if lineDigest(markLateLine(ts, addressed, now)) == lineDigest("please restart") {
		t.Error("two texts that differ in their blank lines look like one")
	}
}

// earlierInThread is what a reply shows of its thread, longer than the marks of
// two lines.
var earlierInThread = "Thread context (9 earlier messages):\n" + strings.Repeat("@example: an earlier message of this thread\n", 9) + "\n---\n\n"

// The reminder budget measures a line without its mark (gp-xfnj3). Else a late
// copy has room for less of its thread, of its peers' lines or of the reply how-to
// than the copy before it. That makes it another line: it is posted again although
// the first copy landed, and it is called lost.
func TestTheLateMarkTakesNoRoomInTheBudget(t *testing.T) {
	written := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ts := slackTSFromTime(written)
	for name, post := range map[string]func(budget int, body string) string{
		"a reply in a thread": func(budget int, body string) string {
			text, _, _, _, _ := composeChannelReminderText(channelReminderParts{anchor: "[reply in thread 1.000001]", preamble: earlierInThread, body: body, files: "a file"}, "a peer's line", "the reply how-to", budget)
			return text
		},
		"a line behind lines of peers": func(budget int, body string) string {
			peers := []peerContextItem{{Label: "example", TS: "1.000001", Text: "the first"}, {Label: "example", TS: "1.000002", Text: "the second"}, {Label: "example", TS: "1.000003", Text: "the third"}}
			text, _ := peerRecovery(config{reminderTextBudget: budget, peerContext: newPeerContextBuffer()}, "C1", body, peers)
			return text
		},
	} {
		var others []int
		for budget := 200; budget < 1000; budget++ {
			first := lineDigest(post(budget, lateLineText))
			for _, age := range []time.Duration{5 * time.Minute, 26 * time.Hour} {
				if lineDigest(post(budget, markLateLine(ts, lateLineText, written.Add(age)))) != first {
					others = append(others, budget)
					break
				}
			}
		}
		if len(others) > 0 {
			t.Errorf("%s: the late copy is another line at %d of 800 budgets, from %d to %d", name, len(others), others[0], others[len(others)-1])
		}
	}
}

// The same on the road itself: nobody vouched for the first copy of a buffered
// reply, and the hold loop puts the line together again, now with a mark.
func TestAHeldReplyShowsTheThreadItsFirstCopyShowed(t *testing.T) {
	withBudget := func(budget int) (config, *gcRouterStub) {
		cfg, gc := lateLineConfig(t, "full")
		cfg.reminderTextBudget, cfg.replyHelp = budget, newOncePerChannel()
		if err := installInboundRecovery(&cfg); err != nil {
			t.Fatal(err)
		}
		return cfg, gc
	}
	reply := testPending("C1", "", lateLineText)
	reply.inbound.ReplyToMessageID = "1700000000.000100"
	reply.threadAnchor, reply.preamble, reply.body = "[reply in thread 1700000000.000100]", earlierInThread, lateLineText
	for _, budget := range []int{350, 450, 500, 550, 600, 650, 750} {
		// Not late yet, and late for the hold loop, which looks 20 seconds on.
		reply.inbound.ProviderMessageID = slackTSFromTime(time.Now().Add(-lateLineAge + 18*time.Second))
		cfg, gc := withBudget(budget)
		if err := deliverCoalescedBatch(cfg, "C1", []pendingChannelInbound{reply}); err != nil {
			t.Fatal(err)
		}
		first := onlyInbound(t, gc)
		cfg, gc = withBudget(budget)
		late := sendHeld(t, cfg, gc, func(r *inboundRecovery) error { return r.hold(reply, deliveryReceipt{}, false) })
		if strings.Contains(first, lateLineLead) || strings.Count(late, lateLineLead) != 1 {
			t.Fatalf("budget %d: the first copy %q and the held one %q, want a mark on the second only", budget, first, late)
		}
		if lineDigest(late) != lineDigest(first) {
			t.Errorf("budget %d: the held copy is another line, %d bytes with its mark after %d", budget, len(late), len(first))
		}
	}
}

// A digest is given the reply how-to by its length without the marks of its lines.
func TestTheMarksOfADigestDoNotPushOutTheReplyHowTo(t *testing.T) {
	for budget := 250; budget <= 700; budget += 50 {
		howTo := func(age time.Duration) bool {
			cfg, gc := lateLineConfig(t, "full")
			cfg.reminderTextBudget, cfg.replyHelp = budget, newOncePerChannel()
			written := time.Now().Add(-age)
			batch := []pendingChannelInbound{testPending("C1", slackTSFromTime(written), lateLineText), testPending("C1", slackTSFromTime(written.Add(time.Second)), "and the other one")}
			if err := deliverCoalescedBatch(cfg, "C1", batch); err != nil {
				t.Fatal(err)
			}
			got := onlyInbound(t, gc)
			if want := map[bool]int{true: 2}[age > lateLineAge]; strings.Count(got, lateLineLead) != want {
				t.Fatalf("digest = %q, want %d marks", got, want)
			}
			return strings.Contains(got, replyHelpBlock(cfg, "C1"))
		}
		if first, late := howTo(time.Minute), howTo(26*time.Minute); first != late {
			t.Errorf("budget %d: the reply how-to is in the first copy: %t, in the late one: %t", budget, first, late)
		}
	}
}

// A name or a line can hold the words of the mark. Only the whole line that the
// adapter writes is one: the rest is somebody's text, and it counts.
func TestWordsOfTheMarkInANameOrALineAreNoMark(t *testing.T) {
	written := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	lead, whole := lateMark(written, written.Add(time.Hour), lateLineAdvice)
	for _, words := range []string{lateLineMark + "x", lead, whole, youngMark(written) + lateLineTwice} {
		for _, mode := range []string{"full", "minimal"} {
			digest := func(age time.Duration) string {
				msg := testPending("C1", slackTSFromTime(written.Add(age)), "yes").inbound
				msg.Actor.DisplayName = "Example " + words
				msg.ReplyToMessageID = "1700000000.000100" // both in one thread: only the header tells them apart
				return lineDigest(formatMentionOnlyReminder(config{injectionMode: mode}, msg, "", ""))
			}
			if digest(0) == digest(5*time.Second) {
				t.Errorf("%s: two lines of a sender whose name holds %q look like one", mode, words)
			}
		}
		line := "I read: " + words + "\nis that so?"
		if got := markLateLine(slackTSFromTime(written), line, written.Add(2*time.Hour)); !strings.HasSuffix(got, "\n"+line) {
			t.Errorf("a line that quotes %q became %q", words, got)
		}
		if lineDigest(line) == lineDigest("I read: is that so?") {
			t.Errorf("a line that quotes %q counts without the quote", words)
		}
	}
}

// The adapter knows a line in a session by its text. A copy that landed is still
// that line when a later try carried another mark, or none (gp-57rt3): else the
// adapter calls it lost and posts it again.
func TestACopyWithAnotherMarkIsTheSameLine(t *testing.T) {
	written := time.Now().Add(-40 * time.Minute).UTC().Truncate(time.Second)
	ts := slackTSFromTime(written)
	marked := func(text string, age time.Duration) string { return markLateLine(ts, text, written.Add(age)) }
	msg := testPending("C1", ts, lateLineText).inbound
	alias := renderAliasDispatch(config{}, msg, "mayor")
	entry := func(text string) []json.RawMessage {
		raw, err := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "sessionId": "conversation-1", "timestamp": written.Add(time.Minute),
			"message": map[string]any{"role": "user", "content": text}})
		if err != nil {
			t.Fatal(err)
		}
		return []json.RawMessage{raw}
	}
	for _, landed := range []time.Duration{0, 5 * time.Minute, 35 * time.Minute} {
		for _, posted := range []time.Duration{0, 5 * time.Minute, 35 * time.Minute} {
			last := msg
			last.Text = marked(lateLineText, posted)
			room := inboundRecoveryEntry{Inbound: msg, HeldAt: written, TargetSessions: []string{"s1"}, Submission: captureRecoverySubmission(last)}
			for _, env := range extmsgEnvelopes {
				if ingestionTranscriptProof(entry(channelReminder(env, "C1", marked(lateLineText, landed), ts, "")), recoveryIngestionProbe(config{}, room)) == nil {
					t.Errorf("channel, short labels %t: the copy marked after %s is not found once a copy marked after %s was posted", env.short, landed, posted)
				}
			}
			held := inboundRecoveryEntry{Inbound: msg, HeldAt: written, AliasSessionID: "s1", AliasBody: marked(alias, posted)}
			if ingestionTranscriptProof(entry(marked(alias, landed)), recoveryIngestionProbe(config{}, held)) == nil {
				t.Errorf("alias: the copy marked after %s is not found once a copy marked after %s was posted", landed, posted)
			}
		}
	}
	other := msg
	other.Text = "another line"
	for _, env := range extmsgEnvelopes {
		if ingestionTranscriptProof(entry(channelReminder(env, "C1", lateLineText, ts, "")), recoveryIngestionProbe(config{}, inboundRecoveryEntry{Inbound: other, HeldAt: written, TargetSessions: []string{"s1"}})) != nil {
			t.Errorf("short labels %t: another text was taken for the line", env.short)
		}
	}
}

// channelReminder is a line of a channel as gc shows it to a session, under the
// long or the short labels.
func channelReminder(env extmsgEnvelope, channel, text, ts, root string) string {
	return "<system-reminder>\n" + env.header("slack", channel) + "Example (human): " + text + env.footer(ts, root) + "\n\nReply here\n</system-reminder>"
}

// The journal, the carry to the next conversation and the delivery ledger each
// keep a digest of a line. None of them counts the mark, or a copy that landed
// with another one would not settle them.
func TestEveryRecordOfALineIgnoresItsMark(t *testing.T) {
	written := time.Now().Add(-40 * time.Minute).UTC().Truncate(time.Second)
	ts := slackTSFromTime(written)
	msg := testPending("C1", ts, markLateLine(ts, lateLineText, written.Add(5*time.Minute))).inbound
	cfg := recoveryTestConfig(t, "http://unused.invalid")
	receipt := recoveryReceipt("r1", "s1", true)

	row, err := cfg.inboundJournal.record(cfg, msg, receipt.withDirectMember("s1"))
	if err != nil {
		t.Fatal(err)
	}
	if row.PayloadSHA256 != ingestionDigest(lateLineText) {
		t.Error("the journal counts the mark")
	}
	r := cfg.inboundRecovery
	r.rememberHandoffCarry(cfg, msg, receipt, "", "")
	if len(r.state.HandoffCarry) != 1 {
		t.Fatalf("carries = %d, want 1", len(r.state.HandoffCarry))
	}
	for _, carry := range r.state.HandoffCarry {
		if carry.PayloadSHA256 != ingestionDigest(lateLineText) {
			t.Error("the carry counts the mark")
		}
	}
	m, err := newAckedDeliveryManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	id, _, _, err := m.Admit(msg, nil, "U1", "dm", "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.state.Entries[id].PayloadSHA256 != ingestionDigest(appendAckedDeliveryTag(lateLineText, id)) {
		t.Error("the delivery ledger counts the mark")
	}
}

// gc hands a line it queued to the session in a block of deferred reminders. A
// marked copy in such a block is still the line.
func TestAMarkedCopyInADeferredBlockIsTheSameLine(t *testing.T) {
	written := time.Now().Add(-40 * time.Minute).UTC().Truncate(time.Second)
	ts := slackTSFromTime(written)
	marked := func(text string) string { return markLateLine(ts, text, written.Add(5*time.Minute)) }
	alias := renderAliasDispatch(config{}, testPending("C1", ts, lateLineText).inbound, "mayor")
	for _, tc := range []struct{ kind, block, line string }{
		{"extmsg", gcDeferredBlock(channelReminder(extmsgEnvelopeLong, "C1", marked(lateLineText), ts, "")), lateLineText},
		{"extmsg", gcDeferredBlock(channelReminder(extmsgEnvelopeShort, "C1", marked(lateLineText), ts, "")), lateLineText},
		{"session", gcDeferredBlock(marked(alias)), alias},
	} {
		row := inboundJournalRecord{ProofKind: tc.kind, Channel: "C1", MessageTS: ts, PayloadSHA256: lineDigest(tc.line)}
		if !ingestionMatchesDeferred(tc.block, row) {
			t.Errorf("%s: the marked copy is not found in %q", tc.kind, tc.block)
		}
		row.PayloadSHA256 = lineDigest("another line")
		if ingestionMatchesDeferred(tc.block, row) {
			t.Errorf("%s: another line is found in %q", tc.kind, tc.block)
		}
	}
}

// A session that hands off gets its unread lines again in its next
// conversation, for up to two hours. That one can have answered the line and left no
// sign of it, so the copy says that it may be the second one, also while it is young.
func TestALineCarriedToTheNextConversationIsMarked(t *testing.T) {
	written := time.Now().Add(-40 * time.Minute).UTC().Truncate(time.Second)
	msg := testPending("C1", slackTSFromTime(written), lateLineText).inbound
	marked := msg // it was late already when it was posted first
	marked.Text = markLateLine(msg.ProviderMessageID, msg.Text, written.Add(5*time.Minute))
	for name, carry := range map[string]inboundHandoffCarry{
		"channel": {Channel: "C1", MessageTS: msg.ProviderMessageID, Inbound: msg, ProofKind: "extmsg"},
		"alias":   {Channel: "C1", MessageTS: msg.ProviderMessageID, Inbound: msg, ProofKind: "session", DirectBody: renderAliasDispatch(config{}, msg, "mayor")},
		"late":    {Channel: "C1", MessageTS: msg.ProviderMessageID, Inbound: marked, ProofKind: "extmsg"},
	} {
		texts := map[string]bool{}
		for _, age := range []time.Duration{time.Second, 20 * time.Second, 2 * time.Minute, 4 * time.Minute, 40 * time.Minute} {
			got := renderHandoffCarryBody(config{}, carry, markSecondCopy, written.Add(age))
			texts[got] = true
			before, _, _ := strings.Cut(got, lateLineText)
			if strings.Count(before, written.Format(time.RFC3339)) != 1 || !strings.Contains(before, " "+lateLineTwice+"\n") || strings.Contains(got, lateLineAdvice) {
				t.Errorf("%s: the copy after %s = %q, want one mark before the line that says it may be the second one", name, age, got)
			}
			if late := strings.Contains(got, lateLineLead); late != (age >= lateLineAge) {
				t.Errorf("%s: the copy after %s calls itself late: %t", name, age, late)
			}
		}
		// gc finishes its own stuck paste only when the next one has the same text.
		if len(texts) != 3 {
			t.Errorf("%s: %d texts in forty minutes, want 3: young, then 3 and 30 minutes", name, len(texts))
		}
	}
}

// The replay age limit counts from the time a line was written, on every road
// that asks for it: the start of the adapter, the redrive command and the
// state the alarm mail names.
func TestTheReplayLimitCountsFromWhenTheLineWasWritten(t *testing.T) {
	r, now := round2Recovery(t)
	var posted []string
	r.send = func(e inboundRecoveryEntry) (deliveryReceipt, error) {
		posted = append(posted, e.Inbound.ProviderMessageID)
		return recoveryReceipt("landed", "s1", true), nil
	}
	old, recent := slackTSFromTime(now.Add(-25*time.Hour)), slackTSFromTime(now.Add(-23*time.Hour))
	for _, ts := range []string{old, recent} {
		p := testPending("C1", ts, lateLineText)
		// Both were given up twenty hours ago, after hours in a buffer.
		r.state.Entries[recoveryKey(p.inbound)] = inboundRecoveryEntry{Inbound: p.inbound, HeldAt: now.Add(-20 * time.Hour), DeadLetteredAt: now.Add(-20 * time.Hour)}
	}
	set := r.outstandingLosses(*now)
	if got := set[originKey("C1", old)].state; got != "hand_check" {
		t.Errorf("alarm state of the line past the limit = %q, want hand_check", got)
	}
	if got := set[originKey("C1", recent)].state; got != "waiting" {
		t.Errorf("alarm state of the line within the limit = %q, want waiting", got)
	}
	rec := httptest.NewRecorder()
	r.handleRedrive(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{"conversation_id":"C1","preview":true}`)))
	if got := rec.Body.String(); !strings.Contains(got, `"replay_count":1`) || !strings.Contains(got, `"skipped_for_age":1`) {
		t.Errorf("redrive preview = %s, want one line and one skipped for its age", got)
	}
	r.tick(true)
	if len(posted) != 1 || posted[0] != recent {
		t.Errorf("replayed at the start: %q, want only %q", posted, recent)
	}
}

// A mark that says "you may have this already" stays true at each later try, and in a
// post of several lines it holds for each of them.
func TestASecondCopyStaysOneAtEachLaterTry(t *testing.T) {
	written := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ts, older := slackTSFromTime(written), slackTSFromTime(written.Add(-10*time.Minute))
	at := written.Add
	for _, age := range []time.Duration{time.Minute, 5 * time.Minute} {
		if got, want := markLateLine(ts, markSecondCopy(ts, lateLineText, at(age)), at(2*time.Hour)), markSecondCopy(ts, lateLineText, at(2*time.Hour)); got != want {
			t.Errorf("a second copy of %s that the hold loop tries again = %q, want %q", age, got, want)
		}
	}
	for name, post := range map[string]func(now time.Time) string{
		"full": func(now time.Time) string {
			return "[2 messages]\n\n[" + older + "] Example: " + markLateLine(older, "another line", now) + "\n[" + ts + "] Example: " + markLateLine(ts, lateLineText, now)
		},
		"minimal": func(now time.Time) string {
			return "[C1; Example (U1); ts=" + older + "]\n" + markLateLine(older, "another line", now) + "\n\n[C1; Example (U1); ts=" + ts + "]\n" + markLateLine(ts, lateLineText, now)
		},
	} {
		for _, posted := range []time.Duration{0, time.Minute, 5 * time.Minute} {
			first := post(at(posted))
			got := markSecondCopy(ts, first, at(time.Hour))
			if strings.Count(got, lateLineTwice) != 2 || strings.Contains(got, lateLineAdvice) || lineDigest(got) != lineDigest(first) {
				t.Errorf("%s: the second copy of a post first sent after %s = %q, want each mark in it to say that the line may be there already", name, posted, got)
			}
		}
	}
}
