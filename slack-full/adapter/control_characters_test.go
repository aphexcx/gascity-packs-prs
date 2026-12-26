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
		if got := lineDigest(ingestionSanitize(text)); got != ingestionDigest(text) {
			t.Errorf("the digest of %q changed", text)
		}
	}
}
