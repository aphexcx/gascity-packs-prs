package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for gp-i9lia: the hourglass goes from every message that was
// answered. Each one runs the real inbound and publish paths against a
// stand-in for Slack and one for gc; time is the registry's own clock.

// busyRoom is one channel C1 with an adapter in it. The stand-in for Slack
// gives every post the ts 999.000001, so a message with a lower ts came
// before the assistant's answer and one with a higher ts after it.
type busyRoom struct {
	t         *testing.T
	cfg       config
	reactions *reactionRecorder

	mu      sync.Mutex
	at      time.Time
	forward func(ts string) (status int, body string) // gc's answer to one message; nil accepts
}

func newBusyRoom(t *testing.T) *busyRoom {
	t.Helper()
	slackStub, reactions := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	room := &busyRoom{t: t, reactions: reactions, at: time.Now()}
	room.cfg = busyTestConfig(room.gcStub())
	room.restart()
	return room
}

func (b *busyRoom) gcStub() string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Message struct {
				ProviderMessageID string `json:"provider_message_id"`
			} `json:"message"`
			ProviderMessageID string `json:"provider_message_id"`
		}
		_ = json.Unmarshal(raw, &in)
		b.mu.Lock()
		forward := b.forward
		b.mu.Unlock()
		if forward == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		status, body := forward(in.Message.ProviderMessageID + in.ProviderMessageID)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	b.t.Cleanup(srv.Close)
	return srv.URL
}

// restart empties the marks, as a new process of the adapter does.
func (b *busyRoom) restart() {
	b.cfg.busyMarks = newBusyReactionRegistry()
	b.cfg.busyMarks.now = func() time.Time {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.at
	}
}

func (b *busyRoom) wait(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.at = b.at.Add(d)
}

// send runs one Slack message through the inbound path: the copy of the bot
// app that it mentions first, or else of the first app.
func (b *busyRoom) send(user, channel, ts, threadTS, text string) {
	b.t.Helper()
	bot := testBotUserID
	if strings.HasPrefix(text, "<@"+secondBot+">") {
		bot = secondBot
	}
	b.copyFor(bot, user, channel, ts, threadTS, text)
}

// copyFor is one bot app's copy of a message. Every app in a room gets one.
func (b *busyRoom) copyFor(bot, user, channel, ts, threadTS, text string) {
	b.t.Helper()
	raw, err := json.Marshal(slackMessageEvent{Type: "message", Channel: channel, User: user, TS: ts, ThreadTS: threadTS, Text: text})
	if err != nil {
		b.t.Fatal(err)
	}
	env := slackEventEnvelope{Type: "event_callback", Event: raw, Authorizations: []slackEventAuthorization{{UserID: bot, IsBot: true}}}
	processSlackEvent(b.cfg, newTestHandleAliasRegistry(b.t), nil, nil, nil, nil, env, func() {})
}

// say is send for a message that gets its hourglass.
func (b *busyRoom) say(user, ts, threadTS, text string) {
	b.t.Helper()
	b.send(user, "C1", ts, threadTS, text)
	b.expect("add C1/" + ts)
}

// answer publishes the assistant's words; replyTo "" is the top of the channel.
func (b *busyRoom) answer(replyTo string) {
	b.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(publishBody("C1", replyTo)))
	rec := httptest.NewRecorder()
	handlePublish(b.cfg, nil, nil, newPublishDedupCache(publishDedupTTL))(rec, req)
	var receipt publishReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || !receipt.Delivered {
		b.t.Fatalf("answer not delivered: status %d, body %s", rec.Code, rec.Body.String())
	}
}

// expect waits for exactly these reaction calls, in any order, and for no other.
func (b *busyRoom) expect(want ...string) {
	b.t.Helper()
	got := []string{}
	limit := time.After(3 * time.Second)
	for len(got) < len(want) {
		select {
		case rec := <-b.reactions.ch:
			got = append(got, rec.op+" "+rec.channel+"/"+rec.timestamp)
		case <-limit:
			slices.Sort(got)
			slices.Sort(want)
			b.t.Fatalf("reaction calls = %v, want %v", got, want)
		}
	}
	for quiet := time.After(150 * time.Millisecond); ; {
		select {
		case rec := <-b.reactions.ch:
			got = append(got, rec.op+" "+rec.channel+"/"+rec.timestamp)
			continue
		case <-quiet:
		}
		break
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		b.t.Fatalf("reaction calls = %v, want %v", got, want)
	}
}

const (
	alice = "U_ALICE"
	bob   = "U_BOB"
	toBot = "<@" + testBotUserID + "> please look"

	secondBot   = "U0BOTTWO" // another bot app in the same room
	toSecondBot = "<@" + secondBot + "> please look"
	toBothBots  = "<@" + testBotUserID + "> <@" + secondBot + "> please look"
)

// The plain case: four messages at the top of the channel, one answer in
// the thread of the last one.
func TestBusyAnswered_OlderMessagesOfTheSamePersonAreCleared(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"to the bot itself", toBot},
		{"to a handle", "@mayor please look"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := newBusyRoom(t)
			for _, ts := range []string{"100.1", "100.2", "100.3", "100.4"} {
				room.say(alice, ts, "", tc.text)
			}
			room.answer("100.4")
			room.expect("remove C1/100.1", "remove C1/100.2", "remove C1/100.3", "remove C1/100.4")
			if n := room.cfg.busyMarks.size(); n != 0 {
				t.Errorf("%d marks left, want none", n)
			}
		})
	}
}

// A file can be the whole answer.
func TestBusyAnswered_FileAnswerClearsOlderMessages(t *testing.T) {
	room := newBusyRoom(t)
	room.say(alice, "100.1", "", toBot)
	room.say(alice, "100.2", "", toBot)
	clearBusyReaction(room.cfg, "C1", "100.2")
	room.expect("remove C1/100.1", "remove C1/100.2")
}

// What the answer to 100.4 does not answer keeps its hourglass, while the
// older 100.1 of the same person goes.
func TestBusyAnswered_HourglassStaysOn(t *testing.T) {
	for _, tc := range []struct{ name, user, ts, thread, text string }{
		{"a message that came after the answer", alice, "1000.1", "", toBot},
		{"a message between the answered one and the answer", alice, "100.5", "", toBot},
		{"a message of another person", bob, "100.2", "", toBot},
		{"a message for another assistant", alice, "100.2", "", "@deploy please look"},
		{"a mention of another bot app", alice, "100.2", "", toSecondBot},
		{"a message in another thread", alice, "100.2", "99.1", toBot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := newBusyRoom(t)
			room.say(alice, "100.1", "", toBot)
			room.say(tc.user, tc.ts, tc.thread, tc.text)
			room.say(alice, "100.4", "", toBot)
			room.answer("100.4")
			room.expect("remove C1/100.1", "remove C1/100.4")
			if ts, ok := room.cfg.busyMarks.pending("C1", tc.ts); !ok || ts != tc.ts {
				t.Errorf("mark of %s = (%q, %v), want it kept", tc.ts, ts, ok)
			}
			// Its own answer still clears it.
			if tc.ts != "1000.1" {
				room.answer(tc.ts)
				room.expect("remove C1/" + tc.ts)
			}
		})
	}
}

// Two bot apps in one room are two assistants (the outside read of f27a0703,
// finding 4).
func TestBusyAnswered_AnswerForOneBotAppLeavesTheOthers(t *testing.T) {
	room := newBusyRoom(t)
	room.say(alice, "100.1", "", toBot)
	room.say(alice, "100.2", "", toSecondBot)
	room.answer("100.2")
	room.expect("remove C1/100.2")
	room.say(alice, "100.3", "", toBot)
	room.answer("100.3")
	room.expect("remove C1/100.1", "remove C1/100.3")
}

// Whoever else a mention of the bot names, it is a message for that bot.
func TestBusyAnswered_MentionThatNamesAPersonToo(t *testing.T) {
	room := newBusyRoom(t)
	room.say(alice, "100.1", "", toBot+" with <@U0CAROL>")
	room.say(alice, "100.2", "", toBot+", <@"+testBotUserID+">")
	room.say(alice, "100.3", "", toBot)
	room.answer("100.3")
	room.expect("remove C1/100.1", "remove C1/100.2", "remove C1/100.3")
}

// A handle is one assistant, whichever app's copy of a message comes first, and
// also when the message names a bot app beside it.
func TestBusyAnswered_HandleThroughTwoBotApps(t *testing.T) {
	room := newBusyRoom(t)
	room.copyFor(testBotUserID, alice, "C1", "100.1", "", "@mayor please look")
	room.copyFor(secondBot, alice, "C1", "100.2", "", "@mayor please look")
	room.copyFor(testBotUserID, alice, "C1", "100.3", "", "@mayor please look at what <@"+testBotUserID+"> said")
	room.copyFor(testBotUserID, alice, "C1", "100.4", "", "@mayor please look")
	room.expect("add C1/100.1", "add C1/100.2", "add C1/100.3", "add C1/100.4")
	room.answer("100.4")
	room.expect("remove C1/100.1", "remove C1/100.2", "remove C1/100.3", "remove C1/100.4")
}

// One message can mention both bot apps. Each app sends its own copy, in
// either order, and the message is for both: the answer to a later message
// for one of them leaves it, the answer to a later one for both does not.
func TestBusyAnswered_MessageForBothBotApps(t *testing.T) {
	for _, order := range [][]string{{testBotUserID, secondBot}, {secondBot, testBotUserID}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			room := newBusyRoom(t)
			for _, bot := range order {
				room.copyFor(bot, alice, "C1", "100.1", "", toBothBots)
			}
			room.expect("add C1/100.1", "add C1/100.1")
			for _, text := range []string{toBot, toSecondBot} {
				ts := map[string]string{toBot: "100.2", toSecondBot: "100.3"}[text]
				room.say(alice, ts, "", text)
				room.answer(ts)
				room.expect("remove C1/" + ts)
			}
			for _, bot := range []string{secondBot, testBotUserID} {
				room.copyFor(bot, alice, "C1", "100.4", "", "<@"+secondBot+"> <@"+testBotUserID+"> please look")
			}
			room.expect("add C1/100.4", "add C1/100.4")
			room.answer("100.4")
			room.expect("remove C1/100.1", "remove C1/100.4")
		})
	}
}

// An addition in the thread moves the hourglass to the addition. The answer
// there still answers the message at the top, but only when the addition is
// of the same person and for the same assistant.
func TestBusyAnswered_AfterAnAdditionInTheThread(t *testing.T) {
	for _, tc := range []struct {
		name, user, text string
		want             []string
	}{
		{"by the same person", alice, toBot, []string{"remove C1/99.9", "remove C1/100.1", "remove C1/100.3"}},
		{"by another person", bob, toBot, []string{"remove C1/100.3"}},
		{"for another assistant", alice, "@deploy please look", []string{"remove C1/100.3"}},
		{"for another bot app", alice, toSecondBot, []string{"remove C1/100.3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := newBusyRoom(t)
			// An addition in another's thread does not speak for what its own
			// author wrote at the top of the channel.
			room.say(tc.user, "99.9", "", tc.text)
			room.say(alice, "100.1", "", toBot)
			room.say(alice, "100.2", "", toBot)
			room.send(tc.user, "C1", "100.3", "100.2", tc.text)
			room.expect("add C1/100.3", "remove C1/100.2")
			room.answer("100.2")
			room.expect(tc.want...)
		})
	}
}

// The race of codex r8, on the new road: an addition to an older message is
// on its way to gc, and holds that message's mark, when the answer to a later
// one arrives. When the addition then fails, the older message must not get
// its mark back: nothing would clear it any more. One for another bot app was
// not answered and gets it back.
func TestBusyAnswered_FailedAdditionDoesNotRestoreAnAnsweredMark(t *testing.T) {
	t.Run("for the same assistant", func(t *testing.T) { failedAddition(t, toBot, "remove C1/100.1") })
	t.Run("for another bot app", func(t *testing.T) { failedAddition(t, toSecondBot) })
}

func failedAddition(t *testing.T, older string, want ...string) {
	t.Helper()
	room := newBusyRoom(t)
	room.say(alice, "100.1", "", older)
	room.say(alice, "100.2", "", toBot)
	started, fail := make(chan struct{}), make(chan struct{})
	room.mu.Lock()
	room.forward = func(ts string) (int, string) {
		if ts != "100.3" {
			return http.StatusAccepted, ""
		}
		close(started)
		<-fail
		return http.StatusInternalServerError, ""
	}
	room.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		room.send(bob, "C1", "100.3", "100.1", toBot)
	}()
	<-started
	room.answer("100.2")
	room.expect("remove C1/100.2")
	close(fail)
	<-done
	room.expect(want...)
	if n := room.cfg.busyMarks.size(); n != 1-len(want) {
		t.Errorf("%d marks left, want %d", n, 1-len(want))
	}
}

// heldRoom is a room whose gc holds the lines in held: the adapter takes
// their hourglass off and keeps a flag on disk to put it back.
func heldRoom(t *testing.T, held ...string) *busyRoom {
	t.Helper()
	room := newBusyRoom(t)
	marks := room.cfg.busyMarks
	room.cfg = recoveryTestConfig(t, room.gcStub())
	room.cfg.handlePrefix = "@"
	room.cfg.slackBotToken, room.cfg.busyReaction, room.cfg.busyMarks = "test", busyReactionDefault, marks
	if err := installInboundRecovery(&room.cfg); err != nil {
		t.Fatal(err)
	}
	room.forward = func(ts string) (int, string) {
		status := "delivered"
		if slices.Contains(held, ts) {
			status = "pending"
		}
		return http.StatusOK, `{"delivery":{"receipt_id":"r` + ts + `","status":"` + status + `","members":[{"session_id":"s1","status":"` + status + `"}]}}`
	}
	return room
}

// recover lets gc report every held line as delivered.
func (b *busyRoom) recover() {
	b.t.Helper()
	r := b.cfg.inboundRecovery
	r.now = func() time.Time { return time.Now().Add(time.Minute) }
	r.poll = func(_ context.Context, id string) (receiptPollState, deliveryReceipt, error) {
		return receiptPollConcluded, recoveryReceipt(id, "s1", true), nil
	}
	r.tick(false)
	for key, e := range r.state.Entries {
		if e.DeliveredAt.IsZero() {
			b.t.Fatalf("held line %s was not recovered", key)
		}
	}
}

// The held lines go by the same rule: one that was answered through a later
// message gets no hourglass when it is recovered, any other one does.
func TestBusyAnswered_HeldLineAnsweredThroughALaterMessage(t *testing.T) {
	for _, tc := range []struct {
		name, user, thread, text string
		restored                 bool
	}{
		{"of the same person", alice, "", toBot, false},
		{"of another person", bob, "", toBot, true},
		{"for another assistant", alice, "", "@deploy please look", true},
		{"for another bot app", alice, "", toSecondBot, true},
		{"in another thread", alice, "99.1", toBot, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := heldRoom(t, "100.1")
			room.send(tc.user, "C1", "100.1", tc.thread, tc.text)
			room.expect("add C1/100.1", "remove C1/100.1")
			room.say(alice, "100.2", "", toBot)
			room.answer("100.2")
			room.expect("remove C1/100.2")
			room.recover()
			if tc.restored {
				room.expect("add C1/100.1")
			} else {
				room.expect()
			}
		})
	}
}

// toBoth sends both bot apps' copies of a message that mentions both.
func (b *busyRoom) toBoth(ts, threadTS string) {
	b.t.Helper()
	for _, bot := range []string{testBotUserID, secondBot} {
		b.copyFor(bot, alice, "C1", ts, threadTS, toBothBots)
	}
}

// The second app's copy of a held message comes when the line is on disk
// already. The line is for both bot apps all the same.
func TestBusyAnswered_HeldLineForBothBotApps(t *testing.T) {
	t.Run("answered for one of them", func(t *testing.T) {
		room := heldRoom(t, "100.1")
		room.copyFor(secondBot, bob, "C1", "99.1", "", "good morning") // now the adapter knows the second app
		room.toBoth("100.1", "")
		room.expect("add C1/100.1", "remove C1/100.1")
		room.say(alice, "100.2", "", toBot)
		room.answer("100.2")
		room.expect("remove C1/100.2")
		room.recover()
		room.expect("add C1/100.1")
	})
	t.Run("answered for both", func(t *testing.T) {
		room := heldRoom(t, "100.1")
		room.copyFor(secondBot, bob, "C1", "99.1", "", "good morning") // now the adapter knows the second app
		room.toBoth("100.1", "")
		room.expect("add C1/100.1", "remove C1/100.1")
		room.toBoth("100.2", "")
		room.expect("add C1/100.2", "add C1/100.2")
		room.answer("100.2")
		room.expect("remove C1/100.2")
		room.recover()
		room.expect()
	})
}

// An addition for both bot apps speaks for the thread's first message when
// that one was for both too.
func TestBusyAnswered_AdditionForBothBotApps(t *testing.T) {
	room := newBusyRoom(t)
	for _, ts := range []string{"100.1", "100.2"} {
		room.toBoth(ts, "")
		room.expect("add C1/"+ts, "add C1/"+ts)
	}
	room.toBoth("100.3", "100.2")
	room.expect("add C1/100.3", "add C1/100.3", "remove C1/100.2")
	room.answer("100.2")
	room.expect("remove C1/100.1", "remove C1/100.3")
}

// The disk keeps for whom a held line was meant, and so does the mark it gets
// when it is recovered.
func TestBusyAnswered_HeldLinesOfTwoBotAppsAfterARestart(t *testing.T) {
	room := twoHeldLines(t)
	room.restart()
	if err := installInboundRecovery(&room.cfg); err != nil {
		t.Fatal(err)
	}
	room.say(alice, "100.3", "", toSecondBot)
	room.answer("100.3")
	room.expect("remove C1/100.3")
	room.recover()
	room.expect("add C1/100.1")
	room.say(alice, "100.4", "", toSecondBot)
	room.answer("100.4")
	room.expect("remove C1/100.4")
	room.say(alice, "100.5", "", toBot)
	room.answer("100.5")
	room.expect("remove C1/100.1", "remove C1/100.5")
}

// twoHeldLines is a room with one held line for each bot app.
func twoHeldLines(t *testing.T) *busyRoom {
	t.Helper()
	room := heldRoom(t, "100.1", "100.2")
	for ts, text := range map[string]string{"100.1": toBot, "100.2": toSecondBot} {
		room.send(alice, "C1", ts, "", text)
		room.expect("add C1/"+ts, "remove C1/"+ts)
	}
	return room
}

// The history keeps it too, for an adapter that has no state file.
func TestBusyAnswered_HeldLinesOfTwoBotAppsFromTheHistory(t *testing.T) {
	room := twoHeldLines(t)
	for _, e := range room.cfg.inboundRecovery.state.Entries {
		if err := room.cfg.inboundRecovery.writeDead(e, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := newInboundRecovery(filepath.Join(t.TempDir(), "state.json"), room.cfg.inboundDeadLetterDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.importDeadLetters(); err != nil {
		t.Fatal(err)
	}
	room.restart()
	room.cfg.inboundRecovery = r
	room.say(alice, "100.3", "", toSecondBot)
	room.answer("100.3")
	room.expect("remove C1/100.3")
	got := map[string]bool{}
	for _, e := range r.state.Entries {
		got[e.Inbound.ProviderMessageID] = e.BusyReaction
	}
	if want := map[string]bool{"100.1": true, "100.2": false}; !maps.Equal(got, want) {
		t.Errorf("held lines that get their hourglass back = %v, want %v", got, want)
	}
}

// The answered message can be the held one: the session got it from gc's own
// queue. The older messages of the same person are answered all the same.
func TestBusyAnswered_AnswerToAHeldLineClearsOlderMessages(t *testing.T) {
	room := heldRoom(t, "100.2")
	room.say(alice, "100.1", "", toBot)
	room.send(alice, "C1", "100.2", "", toBot)
	room.expect("add C1/100.2", "remove C1/100.2")
	room.answer("100.2")
	// HOLD took the hourglass and the mark off 100.2, so the answer sends the
	// one removal of an answer without a mark. It does no harm.
	room.expect("remove C1/100.1", "remove C1/100.2")
	room.recover()
	room.expect()
}

func TestBusyAnswered_AnswerToAHeldLineLeavesAnotherBotApps(t *testing.T) {
	room := heldRoom(t, "100.2")
	room.say(alice, "100.1", "", toBot)
	room.send(alice, "C1", "100.2", "", toSecondBot)
	room.expect("add C1/100.2", "remove C1/100.2")
	room.answer("100.2")
	room.expect("remove C1/100.2")
}

// After 30 minutes the hourglass is taken off, not only forgotten.

func TestBusyOverdue_AnswerAfterThirtyMinutesClears(t *testing.T) {
	for _, tc := range []struct{ name, replyTo string }{
		{"in the thread", "100.2"},
		{"at the top of the channel", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := newBusyRoom(t)
			room.say(alice, "100.1", "", toBot)
			room.say(alice, "100.2", "", toBot)
			room.wait(busyReactionTTL + time.Minute)
			room.answer(tc.replyTo)
			room.expect("remove C1/100.1", "remove C1/100.2")
		})
	}
}

func TestBusyOverdue_TakenOffWhenSomethingPasses(t *testing.T) {
	for _, tc := range []struct {
		name string
		pass func(*busyRoom)
		also []string
	}{
		{"a message with an hourglass", func(b *busyRoom) { b.send(bob, "C2", "200.1", "", toBot) }, []string{"add C2/200.1"}},
		{"a message without one", func(b *busyRoom) { b.send(bob, "C2", "200.1", "", "just talking") }, nil},
		{"a message that waits in the burst buffer", func(b *busyRoom) {
			b.cfg.coalescer = coalescingTestConfig(b.cfg.gcAPIBase, time.Hour).coalescer
			b.send(bob, "C2", "200.1", "", "just talking")
		}, nil},
		{"an answer elsewhere", func(b *busyRoom) { clearBusyReactionBefore(b.cfg, "C2", "", "999.1") }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := newBusyRoom(t)
			room.say(alice, "100.1", "", toBot)
			room.wait(busyReactionTTL - time.Minute)
			room.say(alice, "100.2", "", toBot) // 100.1 is not overdue yet
			room.wait(2 * time.Minute)
			tc.pass(room)
			room.expect(append(tc.also, "remove C1/100.1")...)
			if _, ok := room.cfg.busyMarks.pending("C1", "100.2"); !ok {
				t.Error("the mark that is not overdue is gone")
			}
		})
	}
}

// An overdue message that arrives again gets its hourglass anew. Taking the
// old one off then would race the new add and leave a live message bare.
func TestBusyOverdue_MessageMarkedAgainKeepsItsHourglass(t *testing.T) {
	room := newBusyRoom(t)
	room.say(alice, "100.1", "", toBot)
	room.wait(busyReactionTTL + time.Minute)
	room.say(alice, "100.1", "", toBot)
	room.answer("100.1")
	room.expect("remove C1/100.1")
}

// An addition took the hourglass over from an earlier one in the same thread.
// That one is bare already, so only the addition's is overdue.
func TestBusyOverdue_NoCallForAnHourglassThatMovedOn(t *testing.T) {
	room := newBusyRoom(t)
	room.say(alice, "100.2", "99.1", toBot)
	room.say(alice, "100.2", "99.1", toBot) // Slack sends a mention of the bot twice
	room.send(alice, "C1", "100.3", "99.1", toBot)
	room.expect("add C1/100.3", "remove C1/100.2")
	room.wait(busyReactionTTL + time.Minute)
	room.send(bob, "C2", "200.1", "", "just talking")
	room.expect("remove C1/100.3")
}

// A restart forgets the marks. The answer names the message it answers.

func TestBusyUnmarked_AnswerAfterARestartClears(t *testing.T) {
	room := newBusyRoom(t)
	room.say(alice, "100.1", "", toBot)
	room.say(alice, "100.2", "", toBot)
	room.restart()
	room.answer("100.2")
	room.expect("remove C1/100.2")
	// The next answers in that thread cost no call.
	room.answer("100.2")
	room.expect()
}

// The answer can name a message inside a thread by that message's own ts.
func TestBusyUnmarked_AnswerToAThreadMessageAfterARestart(t *testing.T) {
	room := newBusyRoom(t)
	room.say(alice, "100.2", "99.1", toBot)
	room.restart()
	room.answer("100.2")
	room.expect("remove C1/100.2")
}

// A line that was held and recovered wears its hourglass again. Its flag on
// disk outlives the restart, but the flag takes nothing off by itself.
func TestBusyUnmarked_RecoveredLineAfterARestart(t *testing.T) {
	room := heldRoom(t, "100.1")
	room.send(alice, "C1", "100.1", "", toBot)
	room.expect("add C1/100.1", "remove C1/100.1")
	room.recover()
	room.expect("add C1/100.1")
	room.restart()
	if err := installInboundRecovery(&room.cfg); err != nil {
		t.Fatal(err)
	}
	room.answer("100.1")
	room.expect("remove C1/100.1")
}

// A held addition says nothing about the message it was added to.
func TestBusyUnmarked_HeldAdditionAfterARestart(t *testing.T) {
	room := heldRoom(t, "100.3")
	room.say(alice, "100.1", "", toBot)
	room.send(alice, "C1", "100.3", "100.1", toBot)
	room.expect("add C1/100.3", "remove C1/100.3")
	room.restart()
	if err := installInboundRecovery(&room.cfg); err != nil {
		t.Fatal(err)
	}
	room.answer("100.1")
	room.expect("remove C1/100.1")
}

// The answer can itself prove that a held addition arrived. The addition is
// answered by then and must not get its hourglass back, nor hide that the
// message it was added to has no mark.
func TestBusyUnmarked_AnswerThatSettlesAHeldAddition(t *testing.T) {
	now := time.Now()
	top, addition := slackTimestamp(now.Add(-2*time.Minute)), slackTimestamp(now.Add(-time.Minute))
	room := heldRoom(t)
	msg := testPending("C1", addition, "work").inbound
	msg.ReplyToMessageID, msg.Actor.ID, msg.ExplicitTarget = top, alice, "mayor"
	room.cfg.busyMarks.markBoth("C1", top, addition, busyAskedOf(msg, ""))
	held := deliveryReceipt{present: true, id: "r", status: "pending", targetSessionID: "gc-1"}
	if err := room.cfg.inboundRecovery.holdAlias(msg, "gc-1", "mayor", "work", held, true); err != nil {
		t.Fatal(err)
	}
	room.restart()
	if err := installInboundRecovery(&room.cfg); err != nil {
		t.Fatal(err)
	}
	recordDeliveredPublish(room.cfg, "C1", top, slackTimestamp(now), "gc-1")
	room.expect("remove C1/" + top)
	for key, e := range room.cfg.inboundRecovery.state.Entries {
		if e.DeliveredAt.IsZero() {
			t.Errorf("the answer did not settle %s: this test shows nothing", key)
		}
	}
}

func TestBusyUnmarked_NoCall(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replyTo string
		set     func(*busyRoom)
	}{
		{"an answer at the top of the channel names no message", "", func(*busyRoom) {}},
		{"BUSY_REACTION is empty", "100.1", func(b *busyRoom) { b.cfg.busyReaction = "" }},
		{"the adapter uses that emoji for another purpose", "100.1", func(b *busyRoom) {
			b.cfg.busyReaction, b.cfg.companyVisibleAcks = ackEmojiEyes, true
		}},
		{"the session put that emoji there itself", "100.1", func(b *busyRoom) {
			b.cfg.inboundJournal = &inboundJournal{dir: b.t.TempDir(), busyEmoji: busyReactionDefault}
			body := `{"conversation":{"conversation_id":"C1"},"message_id":"100.1","emoji":":hourglass:","session_id":"gc-1"}`
			handleReact(b.cfg)(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/react", strings.NewReader(body)))
			b.expect("add C1/100.1")
		}},
		{"the session put it there after more acts than the cache holds", "100.1", func(b *busyRoom) {
			b.cfg.inboundJournal = &inboundJournal{dir: b.t.TempDir(), busyEmoji: busyReactionDefault}
			at := time.Now()
			for i := 0; i <= ingestionActCacheLimit; i++ {
				b.cfg.inboundJournal.cacheSessionActLocked(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: "50.1", Emoji: "eyes", SessionID: "gc-1", Timestamp: at.Add(time.Duration(i))})
			}
			b.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: "100.1", Emoji: busyReactionDefault, SessionID: "gc-1"})
		}},
		{"nobody keeps count of what a session puts there", "100.1", func(b *busyRoom) {
			b.t.Setenv("SLACK_INGESTION_OBSERVER_DISABLED", "1")
			b.cfg.inboundJournal = &inboundJournal{dir: b.t.TempDir(), busyEmoji: busyReactionDefault}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := newBusyRoom(t)
			tc.set(room)
			room.answer(tc.replyTo)
			room.expect()
		})
	}
}
