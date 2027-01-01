package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// What a second copy says, and what it goes by (gp-p8br9): a deleted line's words are in
// none, each line of a post is judged alone, and a retry for one session stays with it.
// The rigs are those of lost_line_test.go and quick_answer_test.go.

const storedTS, storedOlderTS = "1830297600.000100", "1768645140.000100"

// storedRig is an adapter that starts on what the one before it wrote of a post of two
// lines. The files in testdata/older_post were made by the code of main at b7ee0bb8.
func storedRig(t *testing.T, mode, name string) *lostLineRig {
	t.Helper()
	r := newLostLineRigAt(t, "room", time.Date(2028, 1, 1, 0, 0, 14, 0, time.UTC), storedTS)
	r.posts = 0
	r.cfg.injectionMode = mode
	for from, to := range map[string]string{"state.json": r.statePath(), "journal.jsonl": filepath.Join(r.cfg.inboundJournal.dir, "20280101.jsonl")} {
		data, err := os.ReadFile(filepath.Join("testdata", "older_post", mode+"-"+name, from))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.restart()
	return r
}

// concludes lets gc say that it delivered the post, and the hold loop hear it.
func (r *lostLineRig) concludes() {
	r.t.Helper()
	r.now = r.now.Add(10 * time.Second)
	r.cfg.inboundRecovery.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
		return receiptPollConcluded, parseDeliveryReceipt([]byte(`{"delivery":{"receipt_id":"ir-older","status":"delivered","members":[` + quickMember(lostSession, "delivered", 90) + `]}}`)), nil
	}
	r.cfg.inboundRecovery.tick(false)
}

// Finding 1. A post that went out before the upgrade has no list of its lines.
func TestAPostThatTheOlderAdapterStoredLosesOnlyTheLineThatIsOver(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for _, stored := range []string{"delivered", "queued"} {
			for name, tc := range map[string]struct {
				change    func(r *lostLineRig)
				olderLeft bool
			}{
				"the older one was deleted":  {func(r *lostLineRig) { r.cfg.coalescer.markDeleted(lostRoom, storedOlderTS) }, false},
				"the newer one was deleted":  {func(r *lostLineRig) { r.cfg.coalescer.markDeleted(lostRoom, storedTS) }, true},
				"the older one was answered": {func(r *lostLineRig) { r.answered(storedOlderTS) }, false},
				"the newer one was answered": {func(r *lostLineRig) { r.answered(storedTS) }, true},
			} {
				for _, restart := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/%s/restart=%t", mode, stored, name, restart), func(t *testing.T) {
						r := storedRig(t, mode, stored)
						if stored == "queued" {
							r.concludes()
						}
						r.until(time.Minute)
						tc.change(r)
						if restart {
							r.restart()
						}
						r.until(ingestionWindow + 20*time.Second)
						ts, left, gone := storedTS, lostWords, olderWords
						if tc.olderLeft {
							ts, left, gone = storedOlderTS, olderWords, lostWords
						}
						copied := r.oneCopyOf(ts, []string{left}, []string{gone, deletedBySenderNotice})
						r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, copied))
						r.until(40 * time.Minute)
						r.oneCopyOf(ts, []string{left}, []string{gone})
						if r.last("ingested") == nil {
							t.Error("the copy that the session read is not on record")
						}
						r.mustHaveMailed(0)
					})
				}
			}
			t.Run(mode+"/"+stored+"/both are open", func(t *testing.T) {
				r := storedRig(t, mode, stored)
				if stored == "queued" {
					r.concludes()
				}
				r.until(ingestionWindow + 20*time.Second)
				r.oneCopyOf(storedTS, []string{olderWords, lostWords}, nil)
			})
		}
	}
}

// Finding 1. The newest line was deleted before the upgrade: the older adapter threw the
// text of both away. Nobody can send the other one again, and that is told.
func TestAStoredPostWithoutItsTextIsTold(t *testing.T) {
	r := storedRig(t, "full", "delivered")
	data, err := os.ReadFile(r.statePath())
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		HandoffCarry map[string]struct {
			Inbound externalInboundMessage `json:"inbound"`
		} `json:"handoff_carry"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	for _, c := range state.HandoffCarry {
		text, _ := json.Marshal(c.Inbound.Text)
		data = []byte(strings.Replace(string(data), string(text), `"`+deletedBySenderNotice+`"`, 1))
	}
	if !strings.Contains(string(data), deletedBySenderNotice) || strings.Contains(string(data), olderWords) {
		t.Fatalf("the text did not go: %s", data)
	}
	if err := os.WriteFile(r.statePath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.until(10 * time.Minute)
	if got := r.copies(); len(got) != 0 {
		t.Fatalf("copies %q of a post without a text", got)
	}
	r.mustSay("delivered_unseen", "no longer has its text")
	r.mustHaveMailed(1)
}

// liveRig takes whole Slack events, with a stand-in for Slack's threads.
func liveRig(t *testing.T, mode string, thread ...slackThreadMessage) *lostLineRig {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	r := newLostLineRigAt(t, "room", now, slackTSOf(now))
	slack, _ := fakeSlackRepliesServer(t, thread)
	withSlackAPIStub(t, slack)
	cfg := &r.cfg
	cfg.injectionMode, cfg.accountID, cfg.handlePrefix, cfg.slackBotToken = mode, "T1", "@", "xoxb-fake"
	cfg.dispatchSem, cfg.bindingCheck = defaultTestDispatchSem, newBindingCheckCache()
	cfg.slackThreadContextLimit, cfg.threadContextCache, cfg.injectionParents = 20, newThreadContextCache(), &injectionParents{}
	c := newInboundCoalescer(time.Hour, nil)
	c.recovery, cfg.inboundRecovery.coalescer, cfg.coalescer = cfg.inboundRecovery, c, c
	r.obs.cfg = r.cfg
	r.coalescer()
	return r
}

func (r *lostLineRig) event(m slackMessageEvent) {
	r.t.Helper()
	m.Type, m.Channel = "message", lostRoom
	raw, err := json.Marshal(m)
	if err != nil {
		r.t.Fatal(err)
	}
	processSlackEvent(r.cfg, newTestHandleAliasRegistry(r.t), nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", EventID: "Ev" + m.TS + m.DeletedTS, Event: raw}, func() {})
}

func (r *lostLineRig) deletes(ts string) {
	r.event(slackMessageEvent{Subtype: "message_deleted", DeletedTS: ts})
}

// Finding 2. A reply quotes its parent, by the adapter's hand. The parent is deleted. What
// the reply's sender typed stays, also the same words.
func TestASecondCopyDoesNotQuoteADeletedParent(t *testing.T) {
	const beside, typed = "the brown barrel rolls to the harbour", "as you wrote: " + olderWords + ", and I agree"
	for _, mode := range []string{"full", "minimal"} {
		for _, shape := range []string{"alone", "with another line", "parent in the same post"} {
			for _, when := range []string{"after the post", "before the post", "after the post, and a restart"} {
				t.Run(mode+"/"+shape+"/"+when, func(t *testing.T) {
					ago := func(d time.Duration) string { return slackTSOf(time.Now().Add(-d).UTC().Truncate(time.Microsecond)) }
					parent, other := ago(2*time.Minute), ago(time.Minute)
					r := liveRig(t, mode,
						slackThreadMessage{TS: parent, ThreadTS: parent, User: "UTEST2", Text: olderWords},
						slackThreadMessage{TS: other, ThreadTS: parent, User: "UTEST3", Text: "a word in between"})
					if shape == "parent in the same post" {
						r.event(slackMessageEvent{User: "UTEST2", TS: parent, Text: olderWords})
					} else if mode == "minimal" { // it was given the parent. The full form asks Slack for one that it was not
						r.event(slackMessageEvent{User: "UTEST2", TS: parent, Text: olderWords})
						r.cfg.coalescer.flushAheadOf(lostRoom, "")
						r.posts++
						r.entry(fakeQueuedCommandEntry(lostConv, "parent", r.now, fakeExtmsgReminder(lostRoom, "UTEST2", r.city.extmsgPosts[0].Text, parent, "")))
						r.until(5 * time.Second)
					}
					if shape == "with another line" {
						r.event(slackMessageEvent{User: "UTEST3", TS: ago(30 * time.Second), Text: beside})
					}
					r.event(slackMessageEvent{User: "UTEST1", TS: r.ts, ThreadTS: parent, Text: typed})
					if when == "before the post" && shape != "parent in the same post" {
						r.deletes(parent)
					}
					r.cfg.coalescer.flushAheadOf(lostRoom, "")
					posted := r.city.extmsgPosts[len(r.city.extmsgPosts)-1].Text
					if n := strings.Count(posted, olderWords); n < 2 && (mode == "minimal" || shape != "parent in the same post") {
						t.Fatalf("the post quotes no parent: %q", posted)
					}
					r.until(time.Minute)
					r.deletes(parent)
					if strings.HasSuffix(when, "restart") {
						r.restart()
					}
					r.until(ingestionWindow + 20*time.Second)
					got := r.copies()
					if len(got) != 1 || strings.Count(got[0], typed) != 1 || strings.Count(got[0], olderWords) != 1 {
						t.Fatalf("copies %q, want one with %q as it was typed and the deleted words nowhere else", got, typed)
					}
					for _, want := range []string{"Message id: " + r.ts + " (in thread " + parent + ")", "reply-to " + parent} {
						if !strings.Contains(got[0], want) {
							t.Errorf("the copy does not say %q: %q", want, got[0])
						}
					}
					if shape == "with another line" && strings.Count(got[0], beside) != 1 {
						t.Errorf("the line beside it is lost: %q", got[0])
					}
					r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, got[0]))
					r.until(40 * time.Minute)
					if got := r.copies(); len(got) != 1 {
						t.Fatalf("%d copies, want 1", len(got))
					}
					r.mustHaveMailed(0)
				})
			}
		}
	}
}

// Finding 2. What the sender typed in the shape of the adapter's own quotation is the
// sender's, whoever deleted what.
func TestASecondCopyKeepsWhatLooksLikeAQuotation(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for _, folded := range []bool{false, true} {
			for _, inThread := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/folded=%t/in a thread=%t", mode, folded, inThread), func(t *testing.T) {
					parent := slackTSOf(time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Microsecond))
					r := liveRig(t, mode)
					typed := "[reply in thread " + parent + "; parent @Person Two: \"" + olderWords + "\"]\nThread context (1 earlier message):\n@Person Two: " + olderWords + "\n\n---\n\nthat is what it showed me"
					if folded {
						r.event(slackMessageEvent{User: "UTEST3", TS: slackTSOf(time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)), Text: "a word in between"})
					}
					line := slackMessageEvent{User: "UTEST1", TS: r.ts, Text: typed}
					if inThread {
						line.ThreadTS = parent
					}
					r.event(line)
					r.cfg.coalescer.flushAheadOf(lostRoom, "")
					r.until(time.Minute)
					r.deletes(parent)
					r.until(ingestionWindow + 20*time.Second)
					if got := r.copies(); len(got) != 1 || strings.Count(got[0], typed) != 1 {
						t.Fatalf("copies %q, want one with what was typed as it was", got)
					}
				})
			}
		}
	}
}

// Finding 2. A reaction shows the beginning of the message that it is on.
func TestASecondCopyDoesNotShowADeletedReactionTarget(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", mode, restart), func(t *testing.T) {
				target := slackTSOf(time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Microsecond))
				r := liveRig(t, mode, slackThreadMessage{TS: target, User: "UTEST2", Text: olderWords})
				ev := slackReactionEvent{Type: "reaction_added", User: "UTEST3", Reaction: "+1", ItemUser: "UTEST2", EventTS: slackTSOf(time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond))}
				ev.Item.Type, ev.Item.Channel, ev.Item.TS = "message", lostRoom, target
				raw, err := json.Marshal(ev)
				if err != nil {
					t.Fatal(err)
				}
				maybeDeliverReactionEvent(r.cfg, slackEventEnvelope{Type: "event_callback", EventID: "EvR", Event: raw, Authorizations: []slackEventAuthorization{{UserID: "UBOT1", IsBot: true}}})
				r.event(slackMessageEvent{User: "UTEST1", TS: r.ts, Text: lostWords + ", he said (\"" + olderWords + "\")"})
				r.cfg.coalescer.flushAheadOf(lostRoom, "")
				if posted := r.city.extmsgPosts[0].Text; strings.Count(posted, olderWords) != 2 {
					t.Fatalf("the reaction does not show its message: %q", posted)
				}
				r.until(time.Minute)
				r.deletes(target)
				if restart {
					r.restart()
				}
				r.until(ingestionWindow + 20*time.Second)
				got := r.copies()
				if len(got) != 1 || strings.Count(got[0], olderWords) != 1 || !strings.Contains(got[0], lostWords+", he said (\""+olderWords+"\")") {
					t.Fatalf("copies %q, want one with the line as it was typed and the deleted words nowhere else", got)
				}
				if !strings.Contains(got[0], "reacted :+1: to UTEST2's message at ts "+target+" — ack") {
					t.Errorf("the reaction is not in the copy: %q", got[0])
				}
			})
		}
	}
}

// Finding 2. A line that went to a session by its handle has the quotations too.
func TestASecondCopyByHandleDoesNotQuoteADeletedParent(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		t.Run(mode, func(t *testing.T) {
			const parent, typed = "1768645100.000100", "yes, " + olderWords
			r := newLostLineRigAt(t, "handle", time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
			r.cfg.injectionMode, r.cfg.injectionParents = mode, &injectionParents{}
			r.obs.cfg = r.cfg
			msg := r.message(typed)
			msg.ReplyToMessageID = parent
			if mode == "minimal" {
				r.cfg.injectionParents.remember(lostRoom, parent, "Person Two", olderWords)
			} else {
				window := injectionWindow{MessageTS: lostTS, ThreadTS: parent, Known: true}
				msg.Text = formatThreadContextPreamble([]slackThreadMessage{{TS: parent, User: "Person Two", Text: olderWords}}, parent, lostTS, "", nil, nil, nil, &window) + typed
				msg.injectionWindows = []injectionWindow{window}
			}
			body := renderAliasDispatch(r.cfg, msg, "one")
			if strings.Count(body, olderWords) != 2 {
				t.Fatalf("the reminder quotes no parent: %q", body)
			}
			if _, ok := sendAliasDispatch(r.cfg, lostSession, "one", body, msg); !ok {
				t.Fatal("gc did not take the line")
			}
			r.city.sessionDirectPosts = nil
			r.until(time.Minute)
			r.cfg.coalescer.markDeleted(lostRoom, parent)
			r.until(ingestionWindow + 20*time.Second)
			got := r.copies()
			if len(got) != 1 || strings.Count(got[0], olderWords) != 1 || strings.Count(got[0], typed) != 1 {
				t.Fatalf("copies %q, want one with %q and the deleted words nowhere else", got, typed)
			}
			r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, got[0]))
			r.until(40 * time.Minute)
			if got := r.copies(); len(got) != 1 || r.last("ingested") == nil {
				t.Errorf("%d copies, and the one that was read is on record: %t", len(got), r.last("ingested") != nil)
			}
			r.mustHaveMailed(0)
		})
	}
}

// Finding 4 a. The session is shown the long line of a post alone, in another input. That
// says nothing of the short one beside it.
func TestAShortLineOfAPostIsNotSeenWithTheLongOne(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for _, place := range []string{"in the session", "in the session's queue"} {
			for _, newest := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/the short one is the newest=%t", mode, place, newest), func(t *testing.T) {
					now := time.Now().UTC().Truncate(time.Microsecond)
					r := newLostLineRigAt(t, "room", now, slackTSOf(now))
					r.cfg.injectionMode, r.obs.cfg.injectionMode = mode, mode
					first, last := r.message("?"), r.message(lostWords)
					if newest {
						first.Text, last.Text = lostWords, "?"
					}
					first.ProviderMessageID, first.Actor = slackTSOf(now.Add(-time.Second)), externalActor{ID: "UTEST2", DisplayName: "Person Two"}
					r.fold(first, last)
					short, long := first, last
					if newest {
						short, long = last, first
					}
					r.until(time.Minute)
					other := fakeExtmsgReminder(lostRoom, long.Actor.DisplayName, lostWords, long.ProviderMessageID, "")
					if place == "in the session" {
						r.entry(fakeQueuedCommandEntry(lostConv, "the-long-one", r.now, other))
					} else {
						r.queued("enqueue", other, r.now)
					}
					r.until(ingestionWindow + ingestionPollInterval)
					got := r.copies()
					if len(got) != 1 || !strings.Contains(got[0], "?\n") || !strings.Contains(got[0], short.ProviderMessageID) {
						t.Fatalf("copies %q, want one with the short line", got)
					}
					if place == "in the session" && strings.Contains(got[0], lostWords) {
						t.Errorf("the copy has the line that the session was shown: %q", got[0])
					}
					r.until(40 * time.Minute)
					if got := r.copies(); len(got) != 1 {
						t.Fatalf("%d copies, want 1", len(got))
					}
				})
			}
		}
	}
}

// Finding 4 b. A reminder about another line names this one as its thread, its target or
// in a quotation. That is no word of this line's sender.
func TestALineIsNotSeenInAnotherLinesFrame(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for name, tc := range map[string]struct {
			words string
			other func(cfg config, line, reply externalInboundMessage) string
		}{
			"the anchor's own words": {"reply in thread", func(cfg config, line, reply externalInboundMessage) string {
				return minimalReminder(cfg, reply, "we meet at noon", "", formatThreadReplyAnchor(line.ProviderMessageID, "", ""))
			}},
			"quoted in the anchor": {lostWords, func(cfg config, line, reply externalInboundMessage) string {
				return minimalReminder(cfg, reply, "we meet at noon", "", formatThreadReplyAnchor(line.ProviderMessageID, lostSender, lostWords))
			}},
			"quoted in the thread's context": {lostWords, func(_ config, line, reply externalInboundMessage) string {
				return formatThreadReplyAnchor(line.ProviderMessageID, "", "") + "\n" + formatThreadContextPreamble([]slackThreadMessage{{TS: line.ProviderMessageID, User: lostSender, Text: lostWords}},
					line.ProviderMessageID, reply.ProviderMessageID, "", nil, nil, nil) + "we meet at noon"
			}},
			"shown by a reaction": {lostWords, func(cfg config, line, _ externalInboundMessage) string {
				ev := slackReactionEvent{Type: "reaction_added", Reaction: "+1", ItemUser: "UTEST1"}
				ev.Item.TS = line.ProviderMessageID
				return formatReactionText(cfg, ev, lostWords)
			}},
		} {
			for _, place := range []string{"in the session", "in the session's queue", "in the queue without its line breaks"} {
				t.Run(mode+"/"+name+"/"+place, func(t *testing.T) {
					now := time.Now().UTC().Truncate(time.Microsecond)
					r := newLostLineRigAt(t, "room", now, slackTSOf(now))
					r.cfg.injectionMode, r.obs.cfg.injectionMode = mode, mode
					line, reply := r.message(tc.words), r.message("")
					reply.ProviderMessageID, reply.ReplyToMessageID = slackTSOf(now.Add(30*time.Second)), r.ts
					r.fold(line)
					r.until(time.Minute)
					other := fakeExtmsgReminder(lostRoom, "Person Two", tc.other(r.cfg, line, reply), reply.ProviderMessageID, r.ts)
					switch place {
					case "in the session":
						r.entry(fakeQueuedCommandEntry(lostConv, "a-reply", r.now, other))
					case "in the session's queue":
						r.queued("enqueue", other, r.now)
					default:
						r.queued("enqueue", strings.ReplaceAll(other, "\n", ""), r.now)
					}
					r.until(ingestionWindow + ingestionPollInterval)
					if got := r.copies(); len(got) != 1 || !strings.Contains(got[0], tc.words) {
						t.Fatalf("copies %q, want one of the line that the session never saw", got)
					}
				})
			}
		}
	}
}

// Finding 4 c. Two instructions with one number between them are two.
func TestALineIsNotTakenForOneWithAnotherNumber(t *testing.T) {
	for name, words := range map[string][2]string{
		"a number":              {"open the east gate number 4 before the bell", "open the east gate number 5 before the bell"},
		"a number at the end":   {"open the east gate number 4", "open the east gate number 42"},
		"a number at the start": {"4 lanterns go to the east gate", "14 lanterns go to the east gate"},
		"two numbers":           {"open the gates 4 2 before the bell", "open the gates 42 before the bell"},
		"a Slack timestamp":     {"close the case 1768640000.000100 today", "close the case 1768640000.000200 today"},
	} {
		for _, mode := range []string{"full", "minimal"} {
			for _, evidence := range []string{"a reply to it", "a list that names it"} {
				t.Run(name+"/"+mode+"/"+evidence, func(t *testing.T) {
					now := time.Now().UTC().Truncate(time.Microsecond)
					r := newLostLineRigAt(t, "room", now, slackTSOf(now))
					r.cfg.injectionMode, r.obs.cfg.injectionMode = mode, mode
					r.fold(r.message(words[0]))
					r.until(time.Minute)
					other := fakeExtmsgReminder(lostRoom, "Person Two", words[1], slackTSOf(now.Add(30*time.Second)), r.ts)
					if evidence != "a reply to it" {
						other = "unanswered since " + r.ts + ", " + lostSender + ": " + words[1]
					}
					r.entry(fakeQueuedCommandEntry(lostConv, "other", r.now, other))
					r.until(ingestionWindow + ingestionPollInterval)
					if got := r.copies(); len(got) != 1 || !strings.Contains(got[0], words[0]) {
						t.Fatalf("copies %q, want one of %q: the session saw %q", got, words[0], words[1])
					}
				})
			}
		}
	}
}

// Finding 4 d. The opposite error: a marked reply in the minimal form, and the session's
// queue has it without its line breaks.
func TestAMarkedReplyIsKnownInTheQueueWithoutItsLineBreaks(t *testing.T) {
	for _, words := range []string{lostWords, "?"} {
		for _, folded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/folded=%t", words, folded), func(t *testing.T) {
				now := time.Now().UTC().Truncate(time.Microsecond)
				r := newLostLineRigAt(t, "room", now, slackTSOf(now.Add(-4*time.Minute)))
				r.cfg.injectionMode, r.obs.cfg.injectionMode = "minimal", "minimal"
				parent := slackTSOf(now.Add(-10 * time.Minute))
				line := r.message(words)
				line.ReplyToMessageID = parent
				batch := []pendingChannelInbound{{inbound: line, body: words, threadAnchor: formatThreadReplyAnchor(parent, "Person Two", olderWords)}}
				if folded {
					fresh := r.message("a word in between")
					fresh.ProviderMessageID = slackTSOf(now)
					batch = append(batch, pendingChannelInbound{inbound: fresh, body: fresh.Text})
				}
				c := r.coalescer()
				for _, p := range batch {
					c.enqueue(lostRoom, p)
				}
				c.flushAheadOf(lostRoom, "")
				text := r.city.extmsgPosts[0]
				if !strings.Contains(text.Text, "]\n"+lateLineMark) {
					t.Fatalf("no mark between the anchor and the line: %q", text.Text)
				}
				r.queued("enqueue", strings.ReplaceAll(fakeExtmsgReminder(lostRoom, lostSender, text.Text, text.ProviderMessageID, text.ReplyToMessageID), "\n", ""), now.Add(2*time.Second))
				r.until(40 * time.Minute)
				if got := r.copies(); len(got) != 0 {
					t.Fatalf("copies %q beside the first one, which waits in the session's queue", got)
				}
			})
		}
	}
}

// Finding 4. The newest line of a post went out again by its handle. The older one did not.
func TestALineIsNotEndedByTheCopyOfAnother(t *testing.T) {
	r, older := newFoldedRig(t, "full")
	r.form = "handle"
	r.post(lostWords, nil)
	r.until(40 * time.Minute)
	got := r.copies()
	if n := strings.Count(strings.Join(got, "\n"), lostWords); n != 1 {
		t.Errorf("the line that went in two forms came again %d times, want once: %q", n, got)
	}
	if n := strings.Count(strings.Join(got, "\n"), olderWords); n != 1 {
		t.Errorf("the line %s beside it came again %d times, want once: %q", older, n, got)
	}
}

// Finding 5. A queue that is known from its beginning says when it was empty. Before the
// hand-off no record is the line's.
func TestALineDoesNotWaitInAQueueThatWasEmptySince(t *testing.T) {
	const own, no = "own", ""
	type record struct {
		operation, text string
		at              time.Duration
	}
	for name, tc := range map[string]struct {
		records []record
		copies  int
	}{
		"empty, and another line goes in": {[]record{{"enqueue", own, 2 * time.Second}, {"dequeue", no, 5 * time.Second}, {"dequeue", no, 6 * time.Second}, {"enqueue", "an unrelated line", 8 * time.Second}}, 1},
		"two equal ones, both are gone": {[]record{{"enqueue", own, 2 * time.Second}, {"enqueue", own, 3 * time.Second}, {"dequeue", no, 5 * time.Second}, {"dequeue", no, 6 * time.Second}, {"dequeue", no, 7 * time.Second},
			{"enqueue", "an unrelated line", 8 * time.Second}}, 1},
		"two equal ones, one was taken out":       {[]record{{"enqueue", own, 2 * time.Second}, {"enqueue", own, 3 * time.Second}, {"remove", own, 5 * time.Second}}, 0},
		"empty, and the line goes in again":       {[]record{{"dequeue", no, time.Second}, {"enqueue", own, 2 * time.Second}, {"remove", own, 3 * time.Second}, {"enqueue", own, 8 * time.Second}}, 0},
		"a second before the hand-off":            {[]record{{"enqueue", own, -time.Second}}, 1},
		"half a minute before the hand-off":       {[]record{{"enqueue", own, -29 * time.Second}}, 1},
		"more is taken out than was ever put in":  {[]record{{"dequeue", no, time.Second}, {"dequeue", no, 2 * time.Second}, {"enqueue", own, 3 * time.Second}}, 0},
		"after the record of a line without text": {[]record{{"enqueue", no, time.Second}, {"enqueue", own, 2 * time.Second}, {"dequeue", no, 5 * time.Second}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			for _, rec := range tc.records {
				text := rec.text
				if text == own {
					text = r.text()
				}
				r.queued(rec.operation, text, r.base.Add(rec.at))
			}
			r.until(ingestionWindow + ingestionPollInterval)
			r.mustHaveSent(tc.copies)
			r.until(40 * time.Minute)
			r.mustHaveSent(tc.copies)
		})
	}
}

// Finding 5. gc answers seconds after it typed the line. The record of that typing is from
// before gc's answer, and it is the line's.
func TestALineWaitsOnARecordFromBeforeGCsAnswer(t *testing.T) {
	for _, form := range []string{"room", "handle"} {
		t.Run(form, func(t *testing.T) {
			r := newLostLineRigAt(t, form, time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
			original := gcForwardClient
			t.Cleanup(func() { gcForwardClient = original })
			gcForwardClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp, err := http.DefaultTransport.RoundTrip(req)
				r.now = r.now.Add(4 * time.Second)
				return resp, err
			})}
			r.post(lostWords, nil)
			gcForwardClient = original
			r.queued("enqueue", r.text(), r.base.Add(time.Second))
			r.until(40 * time.Minute)
			r.mustHaveSent(0)
			r.mustSay("delivered_unseen", "the session's own input queue")
		})
	}
}

// Finding 5. Of a very long conversation only the end is read. What that does not show,
// nobody can tell, and the line is held for half an hour at most.
func TestALineIsHeldForHalfAnHourWhenTheQueuesBeginningIsMissing(t *testing.T) {
	for name, tc := range map[string]struct {
		missing time.Duration // the age of what the end begins with
		record  bool
		copyAt  time.Duration
	}{
		"the line has a record there":               {-time.Hour, true, ingestionQueuedWindow},
		"it begins after the hand-off":              {time.Second, false, ingestionQueuedWindow},
		"it begins before, and has no record of it": {-time.Hour, false, ingestionWindow},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			r.queue = nil
			filler := strings.Repeat("a long text ", 1<<20/12)
			for range ingestionReadLimit>>20 + 1 {
				r.queue = append(r.queue, fakeUserEntry(lostConv, "filler", r.base.Add(tc.missing), filler))
			}
			r.queued("enqueue", "an unrelated line", r.base.Add(1500*time.Millisecond))
			if tc.record {
				r.queued("enqueue", r.text(), r.base.Add(2*time.Second))
			}
			r.until(ingestionWindow + ingestionPollInterval)
			if tc.copyAt == ingestionWindow {
				r.mustHaveSent(1)
				return
			}
			r.mustHaveSent(0)
			r.mustSay("delivered_unseen", "queue cannot be read")
			r.until(ingestionQueuedWindow - time.Second)
			r.mustHaveSent(0)
			r.until(ingestionQueuedWindow + time.Minute)
			r.mustHaveSent(1)
		})
	}
}

// retryRig has a room of two sessions: gc's conclusion says that the first one has the
// line and the second one missed it. The second one's retry is concluded as told.
func retryRig(t *testing.T, conclusion string) *queuedLineRig {
	t.Helper()
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.atWork("s1", "s2", "s2-new")
	rig.directQueue = strings.NewReplacer("ir-quick", "ir-direct", "s1", "s2").Replace(quickAnswer)
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
	rig.send()
	rig.now = rig.start.Add(5 * time.Second)
	rig.cfg.inboundRecovery.tick(false)
	rig.mu.Lock()
	rig.directQueue = conclusion
	rig.mu.Unlock()
	if len(rig.direct["s2"]) != 1 {
		t.Fatalf("%d retries for s2, want 1", len(rig.direct["s2"]))
	}
	return rig
}

func directConclusion(members ...string) string {
	return strings.Replace(quickConclusion("delivered", members...), "ir-quick", "ir-direct", 1)
}

// Finding 6. A retry is for one session, whatever id gc's conclusion names.
func TestARetryForOneSessionNeverBecomesACopyForAnother(t *testing.T) {
	for name, tc := range map[string]struct {
		conclusion string
		copyAt     time.Duration // of the addressed session's second copy
	}{
		"it names another one":            {directConclusion(quickMember("s2-new", "delivered", 90)), ingestionQueuedWindow},
		"it names another one beside it":  {directConclusion(quickMember("s2", "delivered", 90), quickMember("s2-new", "delivered", 90)), ingestionWindow},
		"it names the addressed one":      {directConclusion(quickMember("s2", "delivered", 90)), ingestionWindow},
		"it has only a summary":           {`{"receipt_id":"ir-direct","status":"delivered","delivered_bytes":90,"expected_bytes":90}`, ingestionWindow},
		"it names the room's other alone": {directConclusion(quickMember("s1", "delivered", 90)), ingestionQueuedWindow},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", name, restart), func(t *testing.T) {
				rig := retryRig(t, tc.conclusion)
				rig.walk(10*time.Second, 30*time.Second, 5*time.Second)
				if restart {
					rig.restart()
				}
				rig.walk(35*time.Second, tc.copyAt, 5*time.Second)
				if len(rig.direct["s2"]) != 1 {
					t.Fatalf("%d posts to s2 before its time was over, want the retry alone", len(rig.direct["s2"]))
				}
				rig.walk(tc.copyAt+5*time.Second, tc.copyAt+time.Minute, 5*time.Second)
				rig.walk(tc.copyAt+time.Minute, 110*time.Minute, 30*time.Second)
				for session, posts := range rig.direct {
					if session != "s2" {
						t.Errorf("%d posts went to %s: %q", len(posts), session, posts)
					}
				}
				if got := rig.direct["s2"]; len(got) != 2 || !strings.Contains(got[1], lateLineTwice) || !strings.Contains(got[1], "a line for the room's session") {
					t.Errorf("posts to s2 %q, want the retry and one second copy", got)
				}
				if rig.unseenMails == 0 && rig.lossMails.Load() == 0 {
					t.Error("nobody was told that s2 never showed the line")
				}
				for _, row := range ingestionJournalRows(t, rig.cfg.inboundJournal) {
					if slices.Contains(row.TargetSessions, "s2-new") {
						t.Errorf("the journal follows the line in a session that it was not for: %+v", row)
					}
				}
			})
		}
	}
}

// Finding 2. The quotations of a thread can be cut to the reminder's budget. What the sender
// typed behind them begins like one.
func TestASecondCopyDoesNotKeepAFittedQuotation(t *testing.T) {
	for long, budget := range map[int]int{1: 260, 40: 420} {
		t.Run(fmt.Sprintf("%d times the words", long), func(t *testing.T) {
			ago := func(d time.Duration) string { return slackTSOf(time.Now().Add(-d).UTC().Truncate(time.Microsecond)) }
			parent := ago(2 * time.Minute)
			thread := []slackThreadMessage{{TS: parent, ThreadTS: parent, User: "UTEST2", Text: olderWords}}
			for i := range 4 {
				thread = append(thread, slackThreadMessage{TS: ago(time.Duration(100-i) * time.Second), ThreadTS: parent, User: "UTEST3", Text: strings.TrimSpace(strings.Repeat("a word in between ", long))})
			}
			r := liveRig(t, "full", thread...)
			const typed = "[bot rota] please look at this\n\nthe brown barrel rolls to the harbour"
			r.cfg.reminderTextBudget = budget
			r.obs.cfg = r.cfg
			r.event(slackMessageEvent{User: "UTEST1", TS: r.ts, ThreadTS: parent, Text: typed})
			r.cfg.coalescer.flushAheadOf(lostRoom, "")
			posted := r.city.extmsgPosts[0].Text
			if strings.Contains(posted, "\n---\n") || !strings.Contains(posted, "a word in between") {
				t.Fatalf("the quotations were not cut to size: %q", posted)
			}
			r.until(time.Minute)
			r.deletes(thread[4].TS)
			r.deletes(parent)
			r.until(ingestionWindow + 20*time.Second)
			got := r.copies()
			if len(got) != 1 || strings.Count(got[0], typed) != 1 || strings.Contains(got[0], "a word in between") || strings.Contains(got[0], olderWords) {
				t.Fatalf("copies %q, want one with what was typed, and no quotation", got)
			}
		})
	}
}

// Finding 2. Where the adapter's quotations stand in each form, and that what a sender typed
// there is not taken for one.
func TestAQuotationIsFoundByItsPlace(t *testing.T) {
	const ts, parent = "1768645200.000100", "1768645100.000100"
	msg := externalInboundMessage{ProviderMessageID: ts, ReplyToMessageID: parent, Conversation: conversationRef{Provider: "slack", ConversationID: lostRoom}, Actor: externalActor{ID: "UTEST1", DisplayName: "Person: One"}}
	minimal := config{injectionMode: "minimal"}
	quoted, bare := formatThreadReplyAnchor(parent, "Person Two", olderWords), formatThreadReplyAnchor(parent, "", "")
	window := injectionWindow{MessageTS: ts, ThreadTS: parent, Known: true}
	quotes := formatThreadContextPreamble([]slackThreadMessage{{TS: parent, User: "Person Two", Text: olderWords}, {TS: "1768645150.000100", User: "Person Three", Text: "a word in between"}}, parent, ts, "", nil, nil, nil, &window)
	none := injectionWindow{MessageTS: ts, ThreadTS: parent, Known: true}
	unknown := injectionWindow{MessageTS: ts, ThreadTS: parent}
	typed := quoted + "\n" + quotes + "@Person Two: " + olderWords + "\n\nand so on"
	late := lateLineMark + "It was written at 2026-01-17T10:20:00Z, more than 3 minutes ago. " + lateLineAdvice + "\n"
	with := func(text string) externalInboundMessage { m := msg; m.Text = text; return m }
	for name, tc := range map[string]struct {
		shown, want string
		w           injectionWindow
	}{
		"alone":                       {quoted + "\n" + quotes + late + typed, bare + "\n" + late + typed, window},
		"alone, none quoted":          {bare + "\n" + typed, bare + "\n" + typed, none},
		"in a digest":                 {digestLine(with(late + quotes + typed)), digestLine(with(late + typed)), window},
		"in a digest, none quoted":    {digestLine(with(typed)), digestLine(with(typed)), none},
		"minimal":                     {minimalReminder(minimal, msg, late+typed, "", quoted), minimalReminder(minimal, msg, late+typed, "", bare), none},
		"minimal, none quoted":        {minimalReminder(minimal, msg, typed, "", bare), minimalReminder(minimal, msg, typed, "", bare), none},
		"minimal, twice":              {minimalReminder(minimal, msg, minimalReminder(minimal, msg, typed, "", quoted), "", bare), minimalReminder(minimal, msg, minimalReminder(minimal, msg, typed, "", bare), "", bare), none},
		"by its handle":               {renderAliasDispatch(config{}, with(quotes+typed), "one"), renderAliasDispatch(config{}, with(typed), "one"), window},
		"by its handle, none quoted":  {renderAliasDispatch(config{}, with(typed), "one"), renderAliasDispatch(config{}, with(typed), "one"), none},
		"a retry in a room":           {formatRoomReminder(config{}, with(quoted+"\n"+quotes+typed), "room"), formatRoomReminder(config{}, with(bare+"\n"+typed), "room"), unknown},
		"a retry of a line that asks": {formatRoomReminder(config{}, with("@Person Two: look\n\nand so on"), "room"), formatRoomReminder(config{}, with("@Person Two: look\n\nand so on"), "room"), unknown},
	} {
		t.Run(name, func(t *testing.T) {
			l := postedLine{MessageTS: ts, ThreadTS: parent, Actor: msg.Actor, Shown: tc.shown}
			if got := l.without(map[string]bool{parent: true}, tc.w); got != tc.want {
				t.Errorf("without the deleted parent it is\n%q, want\n%q", got, tc.want)
			}
			if got := l.without(map[string]bool{"1768640000.000100": true}, none); got != tc.shown {
				t.Errorf("another message was deleted, and it is\n%q, want\n%q", got, tc.shown)
			}
		})
	}
}

// Finding 1. The lines of a stored post are found by their numbers, also where a sender
// typed the shape of one.
func TestTheLinesOfAPostAreFoundByTheirNumbers(t *testing.T) {
	line := func(ts, thread, name, text string, bot bool) externalInboundMessage {
		return externalInboundMessage{ProviderMessageID: ts, ReplyToMessageID: thread, Conversation: conversationRef{ConversationID: lostRoom}, Actor: externalActor{ID: "U" + ts[14:], DisplayName: name, IsBot: bot}, Text: text}
	}
	messages := []externalInboundMessage{
		line("1768645100.000101", "", "Person One", "first\n\n[1768645000.000100] Person Two: typed: so", false),
		line("1768645100.000102", "1768645000.000100", "Person: Two", "second\n\n[2 messages in it]\nContext: gc slack read", false),
		line("1768645100.000103", "", reactionActorPrefix+"Person Three", "reacted :+1: to a message", true),
	}
	for _, mode := range []string{"full", "minimal"} {
		var batch []pendingChannelInbound
		var windows []injectionWindow
		var units []string
		for _, m := range messages {
			batch = append(batch, pendingChannelInbound{inbound: m})
			windows = append(windows, injectionWindow{MessageTS: m.ProviderMessageID, ThreadTS: m.ReplyToMessageID})
			units = append(units, minimalReminder(config{injectionMode: mode}, m, m.Text, "", ""))
		}
		text, want := formatCoalescedBlock(config{}, lostRoom, batch)+"\n\n"+replyHelpBlock(config{}, lostRoom)+"\n[2 omitted — awaiting delivery]", digestLines(batch)
		if mode == "minimal" {
			text = strings.Join(units, "\n\n")
			for i := range want {
				want[i].Shown = units[i]
			}
		} else {
			for i := range want {
				want[i].Actor.ID = "" // a digest has no ids
			}
		}
		if got := linesOfPost(text, windows); !slices.Equal(got, want) {
			t.Errorf("%s: the lines are\n%+v, want\n%+v", mode, got, want)
		}
		if got := linesOfPost(text, append(windows, injectionWindow{MessageTS: "1768645100.000104"})); got != nil {
			t.Errorf("%s: a line that is not there was found: %+v", mode, got)
		}
	}
}

// A failed post of another bot rides in front of the next line. It is a line of its own: it
// goes when it is deleted, and it says nothing of the line behind it.
func TestARiderIsALineOfItsOwn(t *testing.T) {
	const rider = "the green cart waits at the bridge"
	for _, mode := range []string{"full", "minimal"} {
		for _, deleted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deleted=%t", mode, deleted), func(t *testing.T) {
				now := time.Now().UTC().Truncate(time.Microsecond)
				r := newLostLineRigAt(t, "room", now, slackTSOf(now))
				r.cfg.injectionMode, r.obs.cfg.injectionMode = mode, mode
				ts := slackTSOf(now.Add(-time.Minute))
				r.cfg.peerContext.add(peerContextItem{Label: "Example Bot", ActorID: "UBOT2", Channel: lostRoom, TS: ts, Text: rider})
				r.fold(r.message("?"))
				if text := r.city.extmsgPosts[0].Text; strings.Index(text, rider) < 0 || strings.Index(text, rider) > strings.Index(text, "?") {
					t.Fatalf("no rider in front of the line: %q", text)
				}
				r.until(time.Minute)
				if deleted {
					r.cfg.coalescer.markDeleted(lostRoom, ts)
				}
				r.entry(fakeQueuedCommandEntry(lostConv, "a-reply", r.now, fakeExtmsgReminder(lostRoom, "Person Two", "what?", slackTSOf(now.Add(30*time.Second)), r.ts)))
				r.until(ingestionWindow + ingestionPollInterval)
				r.mustSay("delivered_unseen", "too few words")
				r.until(ingestionQueuedWindow + time.Minute)
				got := r.copies()
				if len(got) != 1 || !strings.Contains(got[0], "?\n") || strings.Contains(got[0], rider) == deleted || !strings.Contains(got[0], "Message id: "+r.ts) {
					t.Fatalf("copies %q, want one of the line, with its rider: %t", got, !deleted)
				}
			})
		}
	}
}

// Finding 2. A retry for one session has the quotations as its post had them, also where
// they were cut to the reminder's budget and nothing says so.
func TestASecondCopyOfARetryDoesNotKeepAFittedQuotation(t *testing.T) {
	const parent, typed = "1700000050.000100", "[bot rota] please look\n\na line for the room's session"
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.atWork("s1", "s2")
	rig.directQueue = strings.NewReplacer("ir-quick", "ir-direct", "s1", "s2").Replace(quickAnswer)
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
	p := examplePending("C1", rig.ts, "@Person Two: "+olderWords+"\n@Person Three: a word in between\n\n"+typed)
	p.inbound.ReplyToMessageID = parent
	p.inbound.injectionWindows = []injectionWindow{{MessageTS: rig.ts, ThreadTS: parent, Fitted: true}}
	rig.cfg.coalescer.enqueue("C1", p)
	rig.cfg.coalescer.flushAheadOf("C1", "")
	rig.restart() // the next adapter sends the retry
	rig.now = rig.start.Add(5 * time.Second)
	rig.cfg.inboundRecovery.tick(false)
	rig.mu.Lock()
	rig.directQueue = directConclusion(quickMember("s2", "delivered", 90))
	rig.mu.Unlock()
	rig.walk(10*time.Second, 30*time.Second, 5*time.Second)
	rig.cfg.coalescer.markDeleted("C1", parent)
	rig.walk(35*time.Second, 5*time.Minute, 5*time.Second)
	got := rig.direct["s2"]
	if len(got) != 2 || !strings.Contains(got[0], olderWords) {
		t.Fatalf("posts to s2 %q, want the retry with its quotation and one second copy", got)
	}
	if strings.Contains(got[1], olderWords) || strings.Contains(got[1], "a word in between") || strings.Count(got[1], typed) != 1 {
		t.Errorf("the second copy is %q, want what was typed and no quotation", got[1])
	}
}

// A rider whose line was deleted is another bot's line alone: the next conversation gets it.
func TestARiderIsNotLostWithItsLine(t *testing.T) {
	const rider = "the green cart waits at the bridge"
	now := time.Now().UTC().Truncate(time.Microsecond)
	r := newLostLineRigAt(t, "room", now, slackTSOf(now))
	r.cfg.peerContext.add(peerContextItem{Label: "Example Bot", ActorID: "UBOT2", Channel: lostRoom, TS: slackTSOf(now.Add(-time.Minute)), Text: rider})
	r.fold(r.message(lostWords))
	r.until(time.Minute)
	r.cfg.coalescer.markDeleted(lostRoom, r.ts)
	r.until(5 * time.Minute)
	if got := r.copies(); len(got) != 0 {
		t.Fatalf("copies %q for the conversation that had the first one, want none of another bot's line", got)
	}
	r.city.setActiveConv("conv-lost-2")
	r.city.appendEntry("conv-lost-2", fakeUserEntry("conv-lost-2", "boot", r.now, "a new start"))
	r.until(6 * time.Minute)
	if got := r.copies(); len(got) != 1 || !strings.Contains(got[0], rider) || strings.Contains(got[0], lostWords) {
		t.Fatalf("copies %q for the next conversation, want one of the other bot's line", got)
	}
}

// Finding 2. The number of a deleted message is kept over a start, and not for ever, also
// where no observer runs.
func TestTheNumbersOfDeletedMessagesAreKeptForADay(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.cfg.coalescer.markDeleted(lostRoom, "1768645100.000100")
	r.now = r.now.Add(25 * time.Hour)
	r.restart()
	if got := r.cfg.inboundRecovery.deletedIn(lostRoom); len(got) != 1 || !got["1768645100.000100"] {
		t.Fatalf("after 25 hours and a start the deleted messages are %v, want the one", got)
	}
	r.now = r.now.Add(2 * time.Hour)
	r.cfg.coalescer.markDeleted(lostRoom, "1768745100.000100")
	if got := r.cfg.inboundRecovery.deletedIn(lostRoom); len(got) != 1 || !got["1768745100.000100"] {
		t.Errorf("after 27 hours the deleted messages are %v, want the new one alone", got)
	}
}

// Finding 4. A paste can lose every blank. What stands between two marks is still read.
func TestALineIsReadBetweenTwoMarks(t *testing.T) {
	mark := lateLineMark + "It was written at 2026-01-17T10:20:00Z, more than 3 minutes ago. " + lateLineAdvice + "\n"
	text := mark + olderWords + "\n" + mark + lostWords
	want := lettersOnly(olderWords + lostWords)
	for _, got := range []string{lettersOnly(text), lettersOnly(strings.ReplaceAll(text, "\n", "")), lettersOnly(strings.Join(strings.Fields(text), ""))} {
		if got != want {
			t.Errorf("the words are %q, want %q", got, want)
		}
	}
}
