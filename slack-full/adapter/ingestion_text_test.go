package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode"
)

// recordedText stands for a session record that kept the words of a paste but
// not every byte.
var recordedText = strings.NewReplacer("\u200b", "", "\u2060", "", "\ufeff", "", "\u00ad", "", "\u200e", "",
	"\ufe00", "", "\u3164", "", "\x07", "", "\U0001107f", "", "\U00016fe4", "", "\t", "    ", "\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n")

func TestIngestionProofSurvivesATerminalPaste(t *testing.T) {
	anchor := formatThreadReplyAnchor("100.0", "Example", "<https://example.com/file|file> save this")
	for name, text := range map[string]string{
		"thread reply under a link": anchor + "\none",
		"tab":                       "a\tb",
		"soft hyphen":               "a\u00adb",
		"byte order mark":           "\ufeffa",
		"word joiner":               "a\u2060b",
		"direction mark":            "a\u200eb",
		"joined emoji":              "\U0001F468\u200D\U0001F469\u200D\U0001F467",
		"variation selector":        "a\ufe00b",
		"filler letter":             "a\u3164b",
		"control":                   "a\x07b",
		"undrawn marks":             "a\U0001107fb\U00016fe4c",
		"carriage return":           "a\rb\r\nc",
		"line separators":           "a\u2028b\u2029c",
		"plain":                     "one",
	} {
		t.Run(name, func(t *testing.T) {
			at := time.Now().UTC()
			j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return at }}
			msg := externalInboundMessage{Conversation: conversationRef{ConversationID: "C1"}, ProviderMessageID: "100.2", ReplyToMessageID: "100.0", Text: text}
			j.record(config{}, msg, deliveryReceipt{id: "r1", status: "delivered", members: []deliveryReceiptMember{{SessionID: "s1"}}})
			rows, err := (&ingestionObserver{cfg: config{inboundJournal: j}}).pending()
			if err != nil || len(rows) != 1 {
				t.Fatalf("pending=%v err=%v", rows, err)
			}
			ref := ingestionTestRecord("100.2", at, text)
			for _, r := range rows {
				for _, kind := range []string{"user", "attachment"} {
					if ingestionProof(ingestionTestEntry(t, ref, recordedText.Replace(text), kind), r) == nil {
						t.Errorf("%s: the recorded line is not found", kind)
					}
					if ingestionProof(ingestionTestEntry(t, ref, recordedText.Replace(text)+"x", kind), r) != nil {
						t.Errorf("%s: another text counts as the line", kind)
					}
				}
			}
		})
	}
}

// A rune stays as it is, goes, or is a line break: nothing a reader can see goes, and
// nothing that a paste was seen to drop stays.
func TestIngestionTextKeepsWhatIsDrawn(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		in := "a" + string(r) + "b"
		if got := ingestionText(in); got != "ab" && got != in && got != "a\nb" && r != '\t' {
			t.Fatalf("U+%04X became %q", r, got)
		}
	}
	for _, in := range []string{"Ab 1½ €5 <x|y> *b* _i_ `c`", "日本語、かな カナ", "שלום", "привет ß é ã", "👍🏽 ❤ 🇯🇵", "a\u00a0b\u3000c\nd"} {
		if got := ingestionText(in); got != in {
			t.Errorf("%q became %q", in, got)
		}
	}
	for _, r := range []rune{
		0x00AD, 0x061C, 0x180E, 0x200B, 0x200C, 0x200E, 0x202A, 0x2060, 0x2064, 0x2066, 0x206F, 0xFEFF, 0xFFF9, 0x1BCA0, 0x1D173, 0xE0001, 0xE0041,
		0x034F, 0x115F, 0x1160, 0x17B4, 0x180B, 0x2065, 0x3164, 0xFE00, 0xFE0E, 0xFE0F, 0xFFA0, 0xFFF0, 0xE0100, 0x1107F, 0x16FE4,
		0x0007, 0x0008, 0x0080, 0x0090, 0x009B, 0x009F,
	} {
		if got := ingestionText("a" + string(r) + "b"); got != "ab" {
			t.Errorf("U+%04X stays, although a paste drops it", r)
		}
	}
}

func TestIngestionProofReadsRowsWithThePlainDigest(t *testing.T) {
	at := time.Now().UTC()
	r := ingestionTestRecord("100.2", at, "a\tb")
	if ingestionProof(ingestionTestEntry(t, r, "a\tb", "user"), r) == nil {
		t.Fatal("a row with the plain digest no longer matches its own text")
	}
}

// Every place that keeps a payload digest and every place that reads one uses
// the same form, so a line is found whichever way it reached the session.
func TestIngestionPayloadDigestHasOneForm(t *testing.T) {
	at := time.Now().UTC()
	// The joined emoji keeps its joiner in the record, so the reading side has to
	// drop it too; the other characters are gone from the record already.
	text := "a\tb\u00ad\u200bc \U0001F468\u200D\U0001F469"
	kept := recordedText.Replace(text)
	msg := externalInboundMessage{Conversation: conversationRef{ConversationID: "C1"}, ProviderMessageID: "100.2", ReplyToMessageID: "100.0", Text: text}

	t.Run("kept", func(t *testing.T) {
		recovery, err := newInboundRecovery("", "")
		if err != nil {
			t.Fatal(err)
		}
		receipt := deliveryReceipt{id: "r1", status: "delivered", members: []deliveryReceiptMember{{SessionID: "s1", Status: "delivered"}}}
		recovery.rememberHandoffCarry(config{inboundJournal: &inboundJournal{dir: t.TempDir()}}, msg, receipt, "", "")
		if len(recovery.state.HandoffCarry) != 1 {
			t.Fatalf("carried lines = %d, want 1", len(recovery.state.HandoffCarry))
		}
		for _, carry := range recovery.state.HandoffCarry {
			if !isLine(kept, carry.PayloadSHA256) {
				t.Error("a carried line keeps another form")
			}
		}
		if r := recoveryIngestionProbe(config{}, inboundRecoveryEntry{Inbound: msg, OriginalReceiptID: "r1", HeldAt: at}); !isLine(kept, r.PayloadSHA256) {
			t.Error("the probe of a held line keeps another form")
		}
		m := newTestAckedManager(t, "http://127.0.0.1:1", "s1", &at)
		id, tagged, _, err := m.Admit(msg, nil, "U1", "priority", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if !isLine(recordedText.Replace(tagged.Text), m.state.Entries[id].PayloadSHA256) {
			t.Error("an acknowledged delivery keeps another form")
		}
	})

	t.Run("read", func(t *testing.T) {
		wrap := func(s string) string { return "<system-reminder>\n" + s + "\n</system-reminder>" }
		line := ingestionTestRecord("100.2", at, "")
		line.PayloadSHA256 = lineDigest(text)
		direct := line
		direct.ProofKind, direct.PayloadSHA256 = "session", lineDigest(wrap(text))
		bare := direct
		bare.PayloadSHA256 = lineDigest(text)
		queued := gcDeferredBlock(ingestionTestReminder(line, kept))
		for name, found := range map[string]bool{
			"its own turn":                ingestionMatches(ingestionTestReminder(line, kept), line),
			"queued":                      ingestionMatchesQueued(queued, line),
			"deferred":                    ingestionMatchesDeferred(queued, line),
			"direct":                      ingestionMatches(wrap(kept), direct),
			"direct, deferred":            ingestionMatchesDeferred(gcDeferredBlock(wrap(kept)), direct),
			"direct, deferred, no frame":  ingestionMatchesDeferred(gcDeferredBlock(kept), bare),
			"direct, deferred, last item": ingestionMatchesDeferred(gcDeferredBlock(wrap("other"), wrap(kept)), direct),
		} {
			if !found {
				t.Errorf("%s: the recorded line is not found", name)
			}
		}
	})
}

// A line that an older adapter carries to the next conversation has the digest of
// every byte. The session got it through a paste, so the carry's own text finds it.
func TestACarryFromBeforeThePasteRuleIsFound(t *testing.T) {
	const text = "under a link <\u200bhttps://example.com/file|file>\tone"
	now := time.Now()
	ts := slackTSFromTime(now)
	rec := inboundJournalRecord{ProofKind: "extmsg", Channel: "C1", MessageTS: ts, ReceiptID: "r1", TargetSessions: []string{"s1"}, DeliveredAt: now, PayloadSHA256: ingestionDigest(text)}
	recovery, err := newInboundRecovery("", "")
	if err != nil {
		t.Fatal(err)
	}
	recovery.state.HandoffCarry = map[string]inboundHandoffCarry{
		ingestionKey(rec, "s1"): {ProofKind: "extmsg", Inbound: testPending("C1", ts, text).inbound, PayloadSHA256: rec.PayloadSHA256},
	}
	for shown, want := range map[string]bool{recordedText.Replace(text): true, recordedText.Replace(text) + "x": false} {
		entry := fakeUserEntry("c", "u", now.Add(time.Second), channelReminder(extmsgEnvelopeShort, "C1", shown, ts, ""))
		if got := recovery.carryProof([]json.RawMessage{entry}, rec) != nil; got != want {
			t.Errorf("%q: found %v, want %v", shown, got, want)
		}
	}
}
