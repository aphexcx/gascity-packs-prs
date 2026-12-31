package main

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
)

// Since gascity 8d729799f2 gc takes the control characters out of a text before
// a session sees it. Before that it kept them. The adapter finds a line in a
// session by a digest of its text, and has to find it under both.

// brokenTag matches a reminder tag, also one that control characters stand in.
var brokenTag = func() *regexp.Regexp {
	const control = `[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x{9f}]*`
	open := strings.Join(strings.Split("system-reminder>", ""), control)
	return regexp.MustCompile(`<` + control + `(?:/` + control + `)?` + open)
}()

// gcShows is what gc leaves of a text (promptsafe.SanitizeForSystemReminder),
// written down here on its own so that the adapter's rule is held against it.
func gcShows(text string, oldGC bool) string {
	if !oldGC {
		text = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
				return -1
			}
			return r
		}, text)
	}
	for brokenTag.MatchString(text) {
		text = brokenTag.ReplaceAllString(text, "")
	}
	return text
}

// queuedByGC is gc's block for one reminder that waited, which gc cleans as a
// whole.
func queuedByGC(reminder string, oldGC bool) string {
	return "<system-reminder>\nYou have a deferred reminder that was queued until a safe boundary:\n\n- [session] " +
		gcShows(reminder, oldGC) + "\n\nHandle them after this turn.\n</system-reminder>\n"
}

var linesWithControlCharacters = map[string]string{
	"colour code":  "\x1b[31mthe build is red\x1b[0m",
	"vertical tab": "first\x0bsecond",
	"U+0085":       "first\u0085second",
}

// recordsOf is every record the adapter keeps of a line to find it by, each with
// the text that was posted under it.
func recordsOf(t *testing.T, msg externalInboundMessage) map[string]struct {
	record inboundJournalRecord
	posted string
} {
	t.Helper()
	type kept = struct {
		record inboundJournalRecord
		posted string
	}
	cfg := recoveryTestConfig(t, "http://unused.invalid")
	receipt := recoveryReceipt("r1", "s1", true).withDirectMember("s1")
	row, err := cfg.inboundJournal.record(cfg, msg, receipt)
	if err != nil {
		t.Fatal(err)
	}
	row.DeliveredAt = time.Now() // the observer reads it from the row's own time
	withDigest := func(sha string) inboundJournalRecord {
		r := row
		r.PayloadSHA256 = sha
		return r
	}
	records := map[string]kept{
		"journal": {row, msg.Text},
		"hold loop": {withDigest(recoveryIngestionProbe(cfg, inboundRecoveryEntry{Inbound: msg, HeldAt: time.Now(),
			TargetSessions: []string{"s1"}}).PayloadSHA256), msg.Text},
	}
	cfg.inboundRecovery.rememberHandoffCarry(cfg, msg, receipt, "", "")
	for _, carry := range cfg.inboundRecovery.state.HandoffCarry {
		records["carry"] = kept{withDigest(carry.PayloadSHA256), msg.Text}
	}
	m, err := newAckedDeliveryManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	id, tagged, _, err := m.Admit(msg, nil, "U1", "dm", "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	records["delivery ledger"] = kept{withDigest(m.state.Entries[id].PayloadSHA256), tagged.Text}
	if len(records) != 4 {
		t.Fatalf("records = %d, want 4", len(records))
	}
	return records
}

// Every record finds the line, pasted at once or handed over by gc's queue, and
// finds no other line in its place.
func TestALineWithAControlCharacterIsKnownAgain(t *testing.T) {
	now := time.Now()
	ts := slackTSFromTime(now)
	texts := map[string]string{"a tag that one holds apart": "say </system-\x1breminder> aloud"}
	for name, text := range linesWithControlCharacters {
		texts[name] = text
	}
	for name, text := range texts {
		for keeper, kept := range recordsOf(t, testPending("C1", ts, text).inbound) {
			for gc, oldGC := range map[string]bool{"old gc": true, "new gc": false} {
				in := func(posted string) map[string]json.RawMessage {
					pasted := channelReminder(extmsgEnvelopeShort, "C1", gcShows(posted, oldGC), ts, "")
					waited := channelReminder(extmsgEnvelopeLong, "C1", posted, ts, "")
					return map[string]json.RawMessage{
						"pasted":              fakeUserEntry("c", "u", now.Add(time.Second), pasted),
						"queued, pasted":      fakeUserEntry("c", "u", now.Add(time.Second), queuedByGC(waited, oldGC)),
						"queued, by a hook":   hookEntry(t, "h", now.Add(time.Second), queuedByGC(waited, oldGC)),
						"queued while it ran": fakeQueuedCommandEntry("c", "u", now.Add(time.Second), pasted),
					}
				}
				for road, entry := range in(kept.posted) {
					if ingestionProof(entry, kept.record) == nil {
						t.Errorf("%s, %s, %s, %s: the line is not known again", name, keeper, gc, road)
					}
				}
				for _, other := range []string{kept.posted + "!", strings.Replace(kept.posted, "s", "", 1), "\t" + kept.posted} {
					for road, entry := range in(other) {
						if ingestionProof(entry, kept.record) != nil {
							t.Errorf("%s, %s, %s, %s: %q was taken for the line", name, keeper, gc, road, other)
						}
					}
				}
			}
		}
	}
}

// A line that the adapter sends straight to a session is posted whole, as its own
// reminder. gc shows that text as it is, and cleans it only in its queue.
func TestADirectLineWithAControlCharacterIsKnownAgain(t *testing.T) {
	now := time.Now()
	for name, text := range linesWithControlCharacters {
		msg := testPending("C1", slackTSFromTime(now), text).inbound
		body := renderAliasDispatch(config{}, msg, "agent")
		probe := recoveryIngestionProbe(config{}, inboundRecoveryEntry{Inbound: msg, HeldAt: now, AliasSessionID: "s1", AliasBody: body})
		for shown, entry := range map[string]json.RawMessage{
			"at once":         fakeUserEntry("c", "u", now.Add(time.Second), body),
			"queue of old gc": hookEntry(t, "h", now.Add(time.Second), queuedByGC(body, true)),
			"queue of new gc": hookEntry(t, "h", now.Add(time.Second), queuedByGC(body, false)),
		} {
			if ingestionProof(entry, probe) == nil {
				t.Errorf("%s, %s: the line is not known again", name, shown)
			}
		}
		other := renderAliasDispatch(config{}, testPending("C1", slackTSFromTime(now), text+"!").inbound, "agent")
		if ingestionProof(fakeUserEntry("c", "u", now.Add(time.Second), other), probe) != nil {
			t.Errorf("%s: another text was taken for the line", name)
		}
	}
}

// What people saw of it: a mail that says a line was not seen, for a line that
// stands in the session.
func TestNoUnseenMailForALineWithAControlCharacter(t *testing.T) {
	for name, text := range linesWithControlCharacters {
		at := time.Now().UTC().Add(-ingestionWindow - time.Minute)
		ts := slackTSFromTime(at)
		cfg := recoveryTestConfig(t, "http://unused.invalid")
		cfg.inboundJournal.now = func() time.Time { return at }
		msg := testPending("C1", ts, text).inbound
		if _, err := cfg.inboundJournal.record(cfg, msg, recoveryReceipt("r1", "s1", true).withDirectMember("s1")); err != nil {
			t.Fatal(err)
		}
		cfg.inboundJournal.now = nil
		mails := 0
		o := &ingestionObserver{cfg: cfg, now: time.Now,
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				return []json.RawMessage{fakeUserEntry("c", "u", at.Add(time.Second), channelReminder(extmsgEnvelopeShort, "C1", gcShows(text, false), ts, ""))}, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error { mails++; return nil }}
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if mails != 0 {
			t.Errorf("%s: %d mail(s) that the line was not seen, want none", name, mails)
		}
	}
}

// An adapter from before the change counted the control characters, and its
// records outlive the update. The line that the old gc showed is still found by
// one of them.
func TestARecordFromBeforeTheChangeStillFindsItsLine(t *testing.T) {
	now := time.Now()
	ts := slackTSFromTime(now)
	for name, text := range linesWithControlCharacters {
		msg := testPending("C1", ts, text).inbound
		body := renderAliasDispatch(config{}, msg, "agent")
		channel := inboundJournalRecord{ProofKind: "extmsg", Channel: "C1", MessageTS: ts, DeliveredAt: now, TargetSessions: []string{"s1"}, PayloadSHA256: ingestionDigest(text)}
		direct := channel
		direct.ProofKind, direct.PayloadSHA256 = "session", ingestionDigest(body)
		reminder := channelReminder(extmsgEnvelopeShort, "C1", text, ts, "")
		for road, tc := range map[string]struct {
			record inboundJournalRecord
			entry  json.RawMessage
		}{
			"pasted":         {channel, fakeUserEntry("c", "u", now.Add(time.Second), reminder)},
			"queued":         {channel, hookEntry(t, "h", now.Add(time.Second), queuedByGC(reminder, true))},
			"direct":         {direct, fakeUserEntry("c", "u", now.Add(time.Second), body)},
			"direct, queued": {direct, hookEntry(t, "h", now.Add(time.Second), queuedByGC(body, true))},
		} {
			if ingestionProof(tc.entry, tc.record) == nil {
				t.Errorf("%s, %s: the line is not found by its old record", name, road)
			}
		}
	}
}

// An adapter from before the change left a carry whose digest counts the control
// characters. This one replays the carry into the next conversation, for a channel
// line without them. That copy is the line: the carry ends there, under the record
// it had, and one more change of conversation posts nothing.
func TestACarryFromBeforeTheChangeIsReplayedOnce(t *testing.T) {
	const session, channel, text = "s1", "C1", "first\u0085second"
	base := time.Date(2026, 1, 16, 9, 0, 0, 0, time.UTC)
	ts := slackTSFromTime(base)
	late := slackTSFromTime(base.Add(-10 * time.Minute))
	line := testPending(channel, ts, text).inbound
	const tagged = "a tag that one holds apart: </system-\x1breminder> second"
	both := formatCoalescedBlock(config{}, channel, []pendingChannelInbound{
		testPending(channel, slackTSFromTime(base.Add(-time.Second)), text), testPending(channel, ts, "third")})
	if !strings.Contains(both, text) {
		t.Fatalf("setup: the coalesced line %q does not hold %q", both, text)
	}
	for name, carry := range map[string]inboundHandoffCarry{
		"single":       {ProofKind: "extmsg", Inbound: line, PayloadSHA256: ingestionDigest(text)},
		"single, late": {ProofKind: "extmsg", Inbound: testPending(channel, late, text).inbound, PayloadSHA256: ingestionDigest(text)},
		"single, tag":  {ProofKind: "extmsg", Inbound: testPending(channel, ts, tagged).inbound, PayloadSHA256: ingestionDigest(tagged)},
		"coalesced":    {ProofKind: "extmsg", Inbound: testPending(channel, ts, both).inbound, PayloadSHA256: ingestionDigest(both)},
		"direct": {ProofKind: "session", Inbound: line, DirectBody: renderAliasDispatch(config{}, line, "agent"),
			PayloadSHA256: ingestionDigest(renderAliasDispatch(config{}, line, "agent"))},
	} {
		for shown, show := range map[string]func(posted string, at time.Time) json.RawMessage{
			"pasted": func(posted string, at time.Time) json.RawMessage { return fakeUserEntry("conv-2", "u", at, posted) },
			"queue of old gc": func(posted string, at time.Time) json.RawMessage {
				return hookEntry(t, "h", at, queuedByGC(posted, true))
			},
			"queue of new gc": func(posted string, at time.Time) json.RawMessage {
				return hookEntry(t, "h", at, queuedByGC(posted, false))
			},
			"another text": func(posted string, at time.Time) json.RawMessage {
				return fakeUserEntry("conv-2", "u", at, strings.Replace(posted, "second", "seconds", 1))
			},
		} {
			t.Run(name+", "+shown, func(t *testing.T) {
				now := base
				city := newFakeHandoffCity(session, "conv-1", func() time.Time { return now })
				city.autoAppendNewConv = false // the test shows the posted text as gc does
				cfg, observer, _ := newHandoffTestHarness(t, city, &now)
				mails := 0
				observer.notify = func(context.Context, []inboundJournalRecord) error { mails++; return nil }
				carries := cfg.inboundRecovery.state.HandoffCarry
				step := func(after time.Duration) {
					t.Helper()
					now = base.Add(after)
					if err := observer.step(context.Background()); err != nil {
						t.Fatal(err)
					}
				}

				// What the old adapter left: its journal row and its carry.
				carry.Channel, carry.MessageTS = channel, carry.Inbound.ProviderMessageID
				carry.ReceiptID, carry.OriginalReceiptID, carry.TargetSession, carry.DeliveredAt = "r1", "r1", session, base
				row := inboundJournalRecord{Phase: "accepted", Provider: "slack", Channel: channel, MessageTS: carry.MessageTS,
					ReceiptID: "r1", Status: "delivered", ProofKind: carry.ProofKind, PayloadSHA256: carry.PayloadSHA256,
					TargetSessions: []string{session}, HandoffSessions: []string{session},
					Windows: []injectionWindow{{MessageTS: carry.MessageTS}}, DeliveredAt: base, StartedAt: base}
				if err := cfg.inboundJournal.append(row); err != nil {
					t.Fatal(err)
				}
				carries[ingestionKey(row, session)] = carry
				for _, entry := range fakeHandoffRequestEntries("conv-1", base.Add(-2*time.Second)) {
					city.appendEntry("conv-1", entry)
				}
				step(5 * time.Second)

				// The next conversation gets the line from the new adapter.
				city.setActiveConv("conv-2")
				city.appendEntry("conv-2", fakeUserEntry("conv-2", "boot-2", base.Add(30*time.Second), "startup prompt"))
				step(35 * time.Second)
				if len(city.sessionDirectPosts) != 1 {
					t.Fatalf("setup: %d posts to the next conversation, want 1", len(city.sessionDirectPosts))
				}
				city.appendEntry("conv-2", show(city.sessionDirectPosts[0], base.Add(36*time.Second)))
				step(40 * time.Second)
				left := len(carries)

				// And one more change of conversation, well inside the two hours.
				city.setActiveConv("conv-3")
				city.appendEntry("conv-3", fakeUserEntry("conv-3", "boot-3", base.Add(time.Minute), "startup prompt"))
				step(65 * time.Second)
				step(ingestionWindow + 5*time.Minute)
				posts := len(city.sessionDirectPosts)

				if shown == "another text" {
					if left != 1 || posts != 2 || mails != 1 {
						t.Errorf("another text was taken for the line: %d carries left, %d posts, %d mails, want 1, 2 and 1", left, posts, mails)
					}
					return
				}
				if left != 0 {
					t.Errorf("the session has the line and its carry is still open")
				}
				if posts != 1 {
					t.Errorf("the line was posted %d times, want once", posts)
				}
				if mails != 0 {
					t.Errorf("%d mail(s) that the line was not seen, want none", mails)
				}
				if _, ok := journalHasStatus(t, cfg.inboundJournal, channel, carry.MessageTS, "ingested"); !ok {
					t.Error("the journal does not have the line as ingested")
				}
				for _, r := range ingestionJournalRows(t, cfg.inboundJournal) {
					if r.MessageTS != "" && (r.PayloadSHA256 != carry.PayloadSHA256 || r.ReceiptID != "r1" && r.OriginalReceiptID != "r1") {
						t.Errorf("a second identity for the line: receipt %q of %q, digest %q", r.ReceiptID, r.OriginalReceiptID, r.PayloadSHA256)
					}
				}
			})
		}
	}
}

// The rule is gc's: these characters go and nothing else does, and a tag that
// only comes together without them goes too.
func TestTheAdapterCleansATextAsGCDoes(t *testing.T) {
	for _, text := range []string{
		"a </system-\x1breminder> b", "<\x00system-reminder\u009f>a", "</system-<\x07/system-reminder>reminder>b", "a <\x7fb> c",
		"\x00\x01\x08\x0b\x0c\x0e\x1f\x7f\u0080\u0085\u009f",
		"\t tab, \n line break, \r\n both", "caf\u00e9 na\u00efve \u00c5\u00a0\u00ad", "\U0001f468\u200d\U0001f469\u200d\U0001f467 \u2764\ufe0f \u65e5\u672c",
	} {
		if got, want := ingestionSanitize(text), gcShows(text, false); got != want {
			t.Errorf("%q becomes %q, gc makes it %q", text, got, want)
		}
	}
	for _, text := range []string{
		"a line", "a\ttab", "two\nlines", "a\r\nb", "caf\u00e9 na\u00efve \u00c5\u00a0\u00ad", "\U0001f468\u200d\U0001f469\u200d\U0001f467 \u2764\ufe0f \u65e5\u672c", "a <b> & </c>",
	} {
		if !isLine(ingestionSanitize(text), ingestionDigest(text)) {
			t.Errorf("a record with the plain digest no longer finds %q", text)
		}
		// Only a text that a paste changes has another digest than before.
		if same := lineDigest(ingestionSanitize(text)) == ingestionDigest(text); same != (ingestionText(text) == text) {
			t.Errorf("the digest of %q is the plain one: %v", text, same)
		}
	}
}
