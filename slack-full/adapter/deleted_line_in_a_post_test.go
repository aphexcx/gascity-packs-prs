package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Lines that come into a room within one buffer window go out as one post, and the
// handoff carry stores that post (gp-z6yl7). When a sender deletes one of the lines
// in Slack, the notice takes the place of that line. The others keep their words and
// their attachment references. Every name, id and text here is made up, gc is a
// stand-in on this machine, and all files are in the test's own folder.

const postRoom = "DTEST41"

// A roomLine is one line that somebody wrote, with a file.
type roomLine struct{ ts, sender, text, file string }

func (l roomLine) url() string { return "file:///tmp/example-inbound/" + l.file + ".png" }

// words are what must not be left of the line when its sender deleted it.
func (l roomLine) words() []string { return []string{l.text, l.file, "FEXAMPLE" + l.sender} }

func (l roomLine) pending(at time.Time) pendingChannelInbound {
	p := pendingChannelInbound{inbound: externalInboundMessage{
		ProviderMessageID: l.ts, DedupKey: "slack-" + l.ts,
		Conversation: conversationRef{Provider: "slack", ConversationID: postRoom, Kind: "dm"},
		Actor:        externalActor{ID: "UEXAMPLE" + l.sender, DisplayName: "Person " + l.sender},
		ReceivedAt:   at, injectionStartedAt: at,
	}, body: l.text}
	if l.file != "" {
		id := "FEXAMPLE" + l.sender
		p.inbound.Attachments = []externalAttachment{{ProviderID: id, URL: l.url(), MIMEType: "image/png"}}
		p.inbound.trustedFilePaths = []string{l.url()}
		p.files = formatInboundFilesBlock([]slackFile{{ID: id, Name: l.file + ".png", MIMEType: "image/png"}}, p.inbound.Attachments)
	}
	p.inbound.Text = p.foldedText()
	return p
}

// postRig is the handoff rig with a room in which several people write.
type postRig struct {
	*joinRig
	before int // the posts to the session before its next conversation began
}

// threeLines gives a room's lines, oldest first. The second one holds a text that
// looks like a key, which the adapter shortens before it makes the post.
func threeLines(base time.Time) (older, middle, newest roomLine) {
	at := func(d time.Duration) string { return slackTSFromTime(base.Add(d)) }
	return roomLine{at(-4 * time.Second), "One", "amber kites cross the north field", "kites"},
		roomLine{at(-3 * time.Second), "Two", "the made-up key is sk-" + strings.Repeat("example", 6) + " for the mill", "mill"},
		roomLine{at(-2 * time.Second), "Three", "seven paper boats drift past", "boats"}
}

func newPostRig(t *testing.T, newest func(time.Time) string) *postRig {
	t.Helper()
	base := time.Date(2026, 1, 20, 9, 0, 0, 0, time.UTC) // newJoinRig's
	return &postRig{joinRig: newJoinRig(t, "sess-post", "conv-post-1", "conv-post-2", postRoom, newest(base))}
}

// flush sends the lines as the coalescer does when their buffer window ends.
func (rig *postRig) flush(lines ...roomLine) {
	rig.t.Helper()
	cfg := rig.cfg
	cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
		return deliverCoalescedBatch(cfg, channel, batch)
	}
	for _, l := range lines {
		cfg.coalescer.enqueue(postRoom, l.pending(rig.now))
	}
	cfg.coalescer.flushAheadOf(postRoom, "")
}

// deletes is Slack's event for a line that its sender deleted.
func (rig *postRig) deletes(l roomLine) {
	rig.t.Helper()
	event, err := json.Marshal(map[string]any{"type": "message", "subtype": "message_deleted", "channel": postRoom, "deleted_ts": l.ts})
	if err != nil {
		rig.t.Fatal(err)
	}
	processSlackEvent(rig.cfg, nil, nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", Event: event}, func() {})
}

// restart is the adapter with nothing left but its files.
func (rig *postRig) restart() {
	rig.t.Helper()
	alerts, cfg := rig.cfg.inboundRecovery.deadLetterAlerts, rig.cfg
	cfg.coalescer = newInboundCoalescer(time.Second, nil)
	if err := installInboundRecovery(&cfg); err != nil {
		rig.t.Fatalf("restart: %v", err)
	}
	cfg.inboundRecovery.now = func() time.Time { return rig.now }
	cfg.inboundRecovery.deadLetterAlerts = alerts
	rig.cfg, rig.obs.cfg = cfg, cfg
}

func (rig *postRig) stateFile() string {
	rig.t.Helper()
	raw, err := os.ReadFile(rig.cfg.inboundRecovery.path)
	if err != nil {
		rig.t.Fatal(err)
	}
	return string(raw)
}

// carry reads the one stored copy from the adapter's file.
func (rig *postRig) carry() inboundHandoffCarry {
	rig.t.Helper()
	state, err := readRecoveryState(rig.cfg.inboundRecovery.path)
	if err != nil {
		rig.t.Fatal(err)
	}
	if len(state.HandoffCarry) != 1 {
		rig.t.Fatalf("setup: %d stored carries, want 1", len(state.HandoffCarry))
	}
	for _, carry := range state.HandoffCarry {
		return carry
	}
	panic("unreachable")
}

// handOff walks through the handoff: the ended conversation never showed the post,
// the next one takes what it is given and ends its turn, and a third one follows. It
// returns what each of the two was given.
func (rig *postRig) handOff() (second, third []string) {
	rig.t.Helper()
	posts := func() []string {
		rig.city.mu.Lock()
		defer rig.city.mu.Unlock()
		return slices.Clone(rig.city.sessionDirectPosts)
	}
	start := rig.now.Sub(rig.base)
	rig.run(rig.now.Add(330*time.Second), map[time.Duration]func(){
		start + 30*time.Second: rig.startSuccessor,
		start + 60*time.Second: func() {
			rig.city.appendEntry(rig.convNew, fakeAssistantEntry(rig.convNew, "second-done", rig.now, "end_turn"))
		},
		start + 4*time.Minute: func() {
			second = posts()
			rig.city.setActiveConv("conv-post-3")
			rig.city.appendEntry("conv-post-3", fakeUserEntry("conv-post-3", "third-boot", rig.now, "startup prompt"))
		},
	})
	return second, posts()[len(second):]
}

// holds checks a text or a file: all of the kept lines, nothing of the deleted ones,
// and one notice for each of these.
func (rig *postRig) holds(what, text string, kept, deleted []roomLine) {
	rig.t.Helper()
	for _, l := range kept {
		want := []string{redactInboundText(l.text)}
		if l.file != "" {
			want = append(want, l.file+".png")
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				rig.t.Errorf("%s lost %q of a line that nobody deleted: %q", what, w, text)
			}
		}
	}
	for _, l := range deleted {
		for _, w := range append(l.words(), redactInboundText(l.text)) {
			if w != "" && strings.Contains(text, w) {
				rig.t.Errorf("%s still holds %q of a deleted line: %q", what, w, text)
			}
		}
	}
	if n := strings.Count(text, deletedBySenderNotice); n != len(deleted) {
		rig.t.Errorf("%s holds the notice %d times, want %d: %q", what, n, len(deleted), text)
	}
}

func urlsOf(lines []roomLine) (urls []string) {
	for _, l := range lines {
		if l.file != "" {
			urls = append(urls, l.url())
		}
	}
	return urls
}

// carryHolds checks the stored carry with its attachment references, and that the
// adapter's file holds nothing of a deleted line anywhere.
func (rig *postRig) carryHolds(kept, deleted []roomLine) {
	rig.t.Helper()
	carry := rig.carry()
	rig.holds("the stored carry", carry.Inbound.Text, kept, deleted)
	var got []string
	for _, a := range carry.Inbound.Attachments {
		got = append(got, a.URL)
	}
	if want := urlsOf(kept); !slices.Equal(got, want) || !slices.Equal(carry.TrustedFilePaths, want) {
		rig.t.Errorf("the stored carry has the attachments %v and the file paths %v, want %v", got, carry.TrustedFilePaths, want)
	}
	file := rig.stateFile()
	for _, l := range deleted {
		for _, w := range l.words() {
			if w != "" && strings.Contains(file, w) {
				rig.t.Errorf("the adapter's file still holds %q of a deleted line", w)
			}
		}
	}
}

// arrives checks that the next conversation is given the post once, as it should be,
// and that no later one is given it again and nobody is told that it was not read.
func (rig *postRig) arrives(kept, deleted []roomLine) {
	rig.t.Helper()
	second, third := rig.handOff()
	if len(second) != 1 {
		rig.t.Fatalf("the next conversation was given %d copies, want 1", len(second))
	}
	rig.holds("the next conversation's copy", second[0], kept, deleted)
	if c := rig.counts(); len(third) != 0 || c.unseen != 0 || c.lossMails != 0 || c.deadLetters != 0 {
		rig.t.Errorf("after the copy arrived: %d more copies, %d alarms that nobody read it, %d loss mails, %d dead letters; want none",
			len(third), c.unseen, c.lossMails, c.deadLetters)
	}
}

// T1, T2 and T5: whichever line is deleted, the stored carry and the next
// conversation have the others whole. The carry is stored at once when gc vouches for
// the post, and by the hold loop when gc's last word comes later.
func TestADeletionTakesOnlyItsOwnLineOutOfTheCarry(t *testing.T) {
	const never, before, after = "no restart", "restart before the deletion", "restart after the deletion"
	for _, mode := range []string{"full", "minimal"} {
		for _, road := range []string{"stored at once", "stored by the hold loop"} {
			for _, which := range []string{"the newest", "the older", "the one between"} {
				for _, restart := range []string{never, before, after} {
					if mode == "minimal" && restart == after {
						continue // the file is the same as in the full form
					}
					t.Run(strings.Join([]string{mode, road, which, restart}, ", "), func(t *testing.T) {
						rig := newPostRig(t, func(base time.Time) string { _, _, l := threeLines(base); return l.ts })
						if mode == "minimal" {
							rig.cfg.injectionMode = mode
							rig.restart()
						}
						older, middle, newest := threeLines(rig.base)
						if road == "stored by the hold loop" {
							rig.city.inboundReceipts[newest.ts] = `{"delivery":{"receipt_id":"rcpt-post","status":"pending","members":[{"session_id":"sess-post","status":"pending"}]}}`
							rig.city.pollResponses["rcpt-post"] = `{"receipt_id":"rcpt-post","state":"pending"}`
						}
						rig.flush(older, middle, newest)
						if road == "stored by the hold loop" {
							if n := len(rig.cfg.inboundRecovery.state.HandoffCarry); n != 0 {
								t.Fatalf("setup: %d carries before gc's last word, want 0", n)
							}
							if restart == before {
								rig.restart()
							}
							rig.city.mu.Lock()
							rig.city.pollResponses["rcpt-post"] = `{"receipt_id":"rcpt-post","state":"concluded","delivery":{"receipt_id":"rcpt-post","status":"delivered","members":[{"session_id":"sess-post","status":"delivered"}]}}`
							rig.city.mu.Unlock()
							rig.run(rig.now.Add(20*time.Second), nil)
						}
						rig.carryHolds([]roomLine{older, middle, newest}, nil)

						deleted := map[string]roomLine{"the newest": newest, "the older": older, "the one between": middle}[which]
						kept := slices.DeleteFunc([]roomLine{older, middle, newest}, func(l roomLine) bool { return l.ts == deleted.ts })
						if restart == before {
							rig.restart()
						}
						rig.deletes(deleted)
						if restart == after {
							rig.restart()
						}
						rig.carryHolds(kept, []roomLine{deleted})
						rig.arrives(kept, []roomLine{deleted})
					})
				}
			}
		}
	}
}

// One deletion after the other: each takes its own line, the same one again changes
// nothing, and a deletion of a line that is not in the post leaves it as it is.
func TestDeletionsOneAfterTheOther(t *testing.T) {
	rig := newPostRig(t, func(base time.Time) string { _, _, l := threeLines(base); return l.ts })
	older, middle, newest := threeLines(rig.base)
	rig.flush(older, middle, newest)
	rig.deletes(roomLine{ts: slackTSFromTime(rig.base.Add(-time.Minute))})
	rig.carryHolds([]roomLine{older, middle, newest}, nil)
	rig.deletes(older)
	rig.deletes(older)
	rig.carryHolds([]roomLine{middle, newest}, []roomLine{older})
	rig.restart()
	rig.deletes(newest)
	rig.carryHolds([]roomLine{middle}, []roomLine{older, newest})
	rig.arrives([]roomLine{middle}, []roomLine{older, newest})
}

// Another bot's line whose own post failed rides ahead of the next post. It is a line
// of that post like the others, also when the post has only one more.
func TestADeletionInAPostThatAnotherBotsLineRidesOn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lines   int
		deleted string
	}{
		{"one line, and it is deleted", 1, "newest"},
		{"one line, and the bot's is deleted", 1, "bot"},
		{"two lines, and the older is deleted", 2, "older"},
		{"two lines, and the newest is deleted", 2, "newest"},
		{"two lines, and the bot's is deleted", 2, "bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPostRig(t, func(base time.Time) string { _, _, l := threeLines(base); return l.ts })
			older, _, newest := threeLines(rig.base)
			// Its key is shortened when the post is made already, so the lines behind move.
			bot := roomLine{slackTSFromTime(rig.base.Add(-8 * time.Second)), "Bot", "the made-up build queue waits for sk-" + strings.Repeat("example", 6), "queue"}
			lines := map[string]roomLine{"newest": newest, "bot": bot}
			if tc.lines == 2 {
				lines["older"] = older
			}
			p := bot.pending(rig.now)
			p.inbound.Actor.IsBot = true
			rig.cfg.peerContext.add(peerContextItem{Label: p.inbound.Actor.DisplayName, ActorID: p.inbound.Actor.ID, Channel: postRoom,
				TS: bot.ts, Text: p.body, Files: p.files, inbound: p.inbound})
			if tc.lines == 2 {
				rig.flush(older, newest)
			} else {
				rig.flush(newest)
			}
			deleted := lines[tc.deleted]
			var kept []roomLine // in the order in which the post names their files
			for _, name := range []string{"older", "newest", "bot"} {
				if l, ok := lines[name]; ok && name != tc.deleted {
					kept = append(kept, l)
				}
			}
			rig.deletes(deleted)
			rig.carryHolds(kept, []roomLine{deleted})
			rig.arrives(kept, []roomLine{deleted})
		})
	}
}

// Controls: without a deletion every line stays, and a post of one line whose sender
// deletes it becomes the notice alone.
func TestACarryWithoutADeletionAndOfOneLine(t *testing.T) {
	rig := newPostRig(t, func(base time.Time) string { _, _, l := threeLines(base); return l.ts })
	older, middle, newest := threeLines(rig.base)
	rig.flush(older, middle, newest)
	rig.restart()
	rig.carryHolds([]roomLine{older, middle, newest}, nil)
	rig.arrives([]roomLine{older, middle, newest}, nil)

	rig = newPostRig(t, func(base time.Time) string { _, _, l := threeLines(base); return l.ts })
	rig.flush(newest)
	rig.deletes(newest)
	carry := rig.carry()
	if carry.Inbound.Text != deletedBySenderNotice || carry.Inbound.Attachments != nil || carry.TrustedFilePaths != nil {
		t.Errorf("a post of one line that was deleted is stored as %q with %v and %v, want the notice alone",
			carry.Inbound.Text, carry.Inbound.Attachments, carry.TrustedFilePaths)
	}
	rig.run(rig.base.Add(time.Minute), map[time.Duration]func(){30 * time.Second: rig.startSuccessor})
	rig.city.mu.Lock()
	defer rig.city.mu.Unlock()
	if posts := rig.city.sessionDirectPosts; len(posts) != 1 || !strings.Contains(posts[0], "(human): "+deletedBySenderNotice+"\n\nMessage id: ") {
		t.Errorf("the next conversation was given %q, want the notice alone, once", posts)
	}
}

// T3, T4 and T5 for the hold loop's entries: gc says that the post did not arrive, a
// line is deleted, and the next tries bring the other line whole and the notice.
func TestADeletionTakesOnlyItsOwnLineOutOfTheHoldLoop(t *testing.T) {
	for _, which := range []string{"the newest", "the older", "none"} {
		for _, restart := range []string{"no restart", "restart before the deletion", "restart after the deletion"} {
			t.Run(which+", "+restart, func(t *testing.T) {
				rig := newPostRig(t, func(base time.Time) string { _, _, l := threeLines(base); return l.ts })
				older, _, newest := threeLines(rig.base)
				rig.city.inboundReceipts[newest.ts] = `{"delivery":{"receipt_id":"rcpt-post","status":"failed","members":[{"session_id":"sess-post","status":"failed"}]}}`
				rig.flush(older, newest)
				rig.city.mu.Lock()
				first := len(rig.city.extmsgPosts)
				rig.city.inboundReceipts = map[string]string{} // from here on gc delivers
				rig.city.mu.Unlock()
				if first != 1 {
					t.Fatalf("setup: %d posts, want one for both lines", first)
				}
				if restart == "restart before the deletion" {
					rig.restart()
				}
				kept, deleted := []roomLine{older, newest}, []roomLine(nil)
				switch which {
				case "the newest":
					kept, deleted = []roomLine{older}, []roomLine{newest}
				case "the older":
					kept, deleted = []roomLine{newest}, []roomLine{older}
				}
				for _, l := range deleted {
					rig.deletes(l)
				}
				if restart == "restart after the deletion" {
					rig.restart()
				}
				for until := rig.now.Add(2 * time.Minute); rig.now.Before(until); rig.now = rig.now.Add(5 * time.Second) {
					rig.cfg.inboundRecovery.tick(false)
				}
				rig.city.mu.Lock()
				defer rig.city.mu.Unlock()
				var text, files []string
				for _, post := range rig.city.extmsgPosts[first:] {
					text = append(text, post.Text)
					for _, a := range post.Attachments {
						files = append(files, a.URL)
					}
				}
				rig.holds(fmt.Sprintf("the hold loop's %d next posts", len(text)), strings.Join(text, "\n"), kept, deleted)
				if want := urlsOf(kept); !slices.Equal(files, want) {
					t.Errorf("the next posts have the attachments %v, want %v", files, want)
				}
			})
		}
	}
}

// A copy that an older adapter stored does not know its lines apart. It is treated as
// before: a deletion under the post's own number leaves the notice alone.
func TestADeletionInACopyFromAnOlderAdapter(t *testing.T) {
	rig := newPostRig(t, func(base time.Time) string { _, _, l := threeLines(base); return l.ts })
	older, middle, newest := threeLines(rig.base)
	rig.flush(older, middle, newest)
	path := rig.cfg.inboundRecovery.path
	var state map[string]any
	if err := json.Unmarshal([]byte(rig.stateFile()), &state); err != nil {
		t.Fatal(err)
	}
	for _, carry := range state["handoff_carry"].(map[string]any) {
		delete(carry.(map[string]any), "lines")
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	rig.restart()
	rig.deletes(newest)
	if carry := rig.carry(); carry.Inbound.Text != deletedBySenderNotice || carry.Inbound.Attachments != nil || carry.TrustedFilePaths != nil {
		t.Errorf("the copy of an older adapter is %q with %v and %v, want the notice alone", carry.Inbound.Text, carry.Inbound.Attachments, carry.TrustedFilePaths)
	}
}

// Lines that cannot be those of the post are not used: such a file does not stop the
// adapter, and nothing of the deleted line stays.
func TestLinesThatDoNotFitThePostAreNotUsed(t *testing.T) {
	const text = "[1.1] one: first\n\n[1.2] two: second"
	good := []postLine{{TS: "1.1", Start: 11, End: 16}, {TS: "1.2", Start: 29, End: 35, Attachments: 1}}
	for name, change := range map[string]func(*postLine){
		"behind the end":   func(l *postLine) { l.End = len(text) + 1 },
		"before the start": func(l *postLine) { l.Start = -1 },
		"end before start": func(l *postLine) { l.End = l.Start - 1 },
		"too many files":   func(l *postLine) { l.Attachments = 2 },
		"too few files":    func(l *postLine) { l.Attachments = 0 },
		"unknown paths":    func(l *postLine) { l.TrustedPaths = 1 },
		"as stored":        func(*postLine) {},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := newInboundRecovery(filepath.Join(t.TempDir(), "state.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			lines := slices.Clone(good)
			change(&lines[1])
			r.state.HandoffCarry["key"] = inboundHandoffCarry{Channel: postRoom, MessageTS: "1.2", Lines: lines,
				Inbound: externalInboundMessage{Text: text, Attachments: []externalAttachment{{URL: "file:///tmp/example/second.png"}}}}
			r.redact(postRoom, "1.2")
			got, want := r.state.HandoffCarry["key"], deletedBySenderNotice
			if name == "as stored" {
				want = "[1.1] one: first\n\n[1.2] two: " + deletedBySenderNotice
			}
			if got.Inbound.Text != want || len(got.Inbound.Attachments) != 0 {
				t.Errorf("the carry is %q with %v, want %q and no attachment", got.Inbound.Text, got.Inbound.Attachments, want)
			}
		})
	}
}
