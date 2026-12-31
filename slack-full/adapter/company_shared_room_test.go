package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// company_shared_room_test.go — a company room that is shared with another
// workspace (Slack Connect). Two things a day in such a room brings: an
// envelope that carries the other workspace's team id, and a post of a bot
// that lives in the other workspace.

const (
	sharedOtherTeam = "T0BBBBBBB"
	sharedWords     = "words that no log line may carry"
)

// sharedRoom is a company room behind the whole /slack/events handler, wired
// as the service wires it: the gateway first, then the install check, then the
// older road.
type sharedRoom struct {
	h       *companyHarness
	gc      *fakeGC
	aliases *handleAliasRegistry
	handler http.HandlerFunc
	events  *sync.WaitGroup
	logs    func() string
}

const sharedSigningSecret = "test-signing-secret"

func newSharedRoom(t *testing.T) *sharedRoom {
	t.Helper()
	withSlackStub(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":false,"error":"user_not_found"}`)
	})
	gc := newFakeGC(t)
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 8)
	h.openBarrier()

	s := &sharedRoom{h: h, gc: gc, aliases: newTestHandleAliasRegistry(t), events: &sync.WaitGroup{}}
	cfg := config{
		gcAPIBase:       gc.server.URL,
		cityName:        "test-city",
		cityPath:        t.TempDir(),
		provider:        "slack",
		accountID:       testTeamID,
		slackSigningKey: sharedSigningSecret,
		handlePrefix:    "@",
		dispatchSem:     h.gw.cfg.dispatchSem,
		eventWG:         s.events,
		companyGateway:  h.gw,
	}
	cfg.installCheck = newInstallChecker(cfg)
	cfg.installCheck.mailSend = nil // observe mode mails nobody; a mail here would be a fault
	s.handler = handleSlackEvents(cfg, s.aliases, nil, nil, nil, nil)

	read, restore := captureLog(t)
	t.Cleanup(restore)
	s.logs = read
	return s
}

// post sends one event in an envelope that names team, as Slack delivers it
// for a shared channel: the authorization is this workspace's installation.
func (s *sharedRoom) post(t *testing.T, team string, ev slackMessageEvent) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"type":                  "event_callback",
		"team_id":               team,
		"api_app_id":            "A0SWITCH",
		"event_id":              "Ev-" + ev.Type + ev.TS,
		"event":                 ev,
		"is_ext_shared_channel": true,
		"context_team_id":       testTeamID,
		"authorizations":        []map[string]any{{"team_id": testTeamID, "user_id": "U0SWITCH", "is_bot": true}},
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	w := httptest.NewRecorder()
	s.handler(w, signedSlackEventRequest(t, sharedSigningSecret, body))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	s.events.Wait()
	s.h.wait()
}

// missedLines are the log lines that say a message did not reach its room.
func (s *sharedRoom) missedLines() []string {
	var out []string
	for _, line := range strings.Split(s.logs(), "\n") {
		if strings.Contains(line, "did not reach its room") {
			out = append(out, line)
		}
	}
	return out
}

// TestSharedRoomOtherTeamsEnvelopeLeavesALine — a message in a company room
// arrives in an envelope that names the other workspace. The room is
// registered under this workspace's team id, so the gateway does not own the
// event and the room wakes no seat for it: one log line says so and why, by ids
// alone.
func TestSharedRoomOtherTeamsEnvelopeLeavesALine(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   slackMessageEvent
	}{
		{"a person's message", slackMessageEvent{Type: "message", User: "U0OUTSIDE"}},
		{"a person's file", slackMessageEvent{Type: "message", Subtype: "file_share", User: "U0OUTSIDE"}},
		{"the mention twin", slackMessageEvent{Type: "app_mention", User: "U0OUTSIDE"}},
		{"a bot's message", slackMessageEvent{Type: "message", Subtype: "bot_message", BotID: "B0OUTSIDE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSharedRoom(t)
			ev := tc.ev
			ev.Channel, ev.TS, ev.Text = testChannelID, "1700000000.000100", sharedWords

			s.post(t, sharedOtherTeam, ev)

			if calls := s.gc.sessionCalls(); len(calls) != 0 {
				t.Errorf("an envelope of the other workspace woke %d session(s) of the room: %+v", len(calls), calls)
			}
			lines := s.missedLines()
			if len(lines) != 1 {
				t.Fatalf("the message reached no seat, and %d log lines say so, want 1. The whole log:\n%s", len(lines), s.logs())
			}
			for _, id := range []string{sharedOtherTeam, testTeamID, testChannelID, ev.TS, "Ev-" + ev.Type + ev.TS} {
				if !strings.Contains(lines[0], id) {
					t.Errorf("the line does not name %s: %s", id, lines[0])
				}
			}
			if strings.Contains(s.logs(), sharedWords) {
				t.Errorf("the log carries the message's text:\n%s", s.logs())
			}
		})
	}
}

// TestSharedRoomOtherTeamsEnvelopeKeepsTheOlderRoad — only the room is passed
// over. The older road still has the event, as for any channel that is no room:
// it hands the message to gc for the channel, and a message that opens with a
// handle still reaches the session of that handle, be it a seat of the room.
func TestSharedRoomOtherTeamsEnvelopeKeepsTheOlderRoad(t *testing.T) {
	s := newSharedRoom(t)
	if err := s.aliases.Set("riley", "riley-main"); err != nil {
		t.Fatal(err)
	}

	s.post(t, sharedOtherTeam, slackMessageEvent{Type: "message", Channel: testChannelID,
		User: "U0OUTSIDE", TS: "1700000000.000100", Text: "@riley: " + sharedWords})
	dispatchInflightWG.Wait()

	if got := s.gc.inboundCalls(); got != 1 {
		t.Errorf("messages handed to gc for the channel = %d, want 1", got)
	}
	calls := s.gc.sessionCalls()
	if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/riley-main/") {
		t.Errorf("sessions reached by the handle = %+v, want riley-main once", calls)
	}
	if lines := s.missedLines(); len(lines) != 1 {
		t.Errorf("lines about the room = %q, want one", lines)
	}
}

// TestSharedRoomLineOnlyForAMissedMessage — the line stands for a message that
// a seat of the room should have had, and for nothing else.
func TestSharedRoomLineOnlyForAMissedMessage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		team  string
		ev    slackMessageEvent
		wakes int
	}{
		{"this workspace's envelope reaches the room", testTeamID,
			slackMessageEvent{Type: "message", Channel: testChannelID, User: "U0OUTSIDE"}, 1},
		{"a channel that is no room", sharedOtherTeam,
			slackMessageEvent{Type: "message", Channel: "C0NOROOM", User: "U0OUTSIDE"}, 0},
		{"somebody of the other workspace joins", sharedOtherTeam,
			slackMessageEvent{Type: "message", Subtype: "channel_join", Channel: testChannelID, User: "U0OUTSIDE"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSharedRoom(t)
			ev := tc.ev
			ev.TS, ev.Text = "1700000000.000100", sharedWords

			s.post(t, tc.team, ev)

			if got := len(s.gc.sessionCalls()); got != tc.wakes {
				t.Errorf("sessions woken = %d, want %d", got, tc.wakes)
			}
			if lines := s.missedLines(); len(lines) != 0 {
				t.Errorf("lines about a missed message = %q, want none", lines)
			}
		})
	}
}

// botLookups is a bots.info stand-in: it counts the lookups and answers each
// one with the answer that stands at that moment.
type botLookups struct {
	n      atomic.Int64
	answer atomic.Value // string: a JSON body, or "" for a 503
}

func (b *botLookups) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/bots.info") {
		_, _ = io.WriteString(w, `{"ok":false,"error":"not_served"}`)
		return
	}
	b.n.Add(1)
	body := b.answer.Load().(string)
	if body == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, body)
}

// newBotRoom is a company room whose bot authors go through the real resolver
// to a bots.info stand-in, on a clock that the test turns.
func newBotRoom(t *testing.T, answer string) (*companyHarness, *fakeGC, *botLookups, func(time.Duration)) {
	t.Helper()
	lookups := &botLookups{}
	lookups.answer.Store(answer)
	withSlackStub(t, lookups.serve)
	gc := newFakeGC(t)
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	clock, err := time.Parse(time.RFC3339, fixedNow)
	if err != nil {
		t.Fatalf("parse clock: %v", err)
	}
	now := func() time.Time { return clock }
	resolver := newBotInfoResolver("xoxb-test")
	resolver.now = now
	h.gw.now, h.gw.authors = now, resolver
	h.openBarrier()
	// sweeps plays d of sweeps, one a minute, as the service runs them.
	sweeps := func(d time.Duration) {
		for end := clock.Add(d); clock.Before(end); {
			clock = clock.Add(companySweepInterval)
			h.gw.sweepOnce()
			h.wait()
		}
	}
	return h, gc, lookups, sweeps
}

// TestSharedRoomOutsideBotIsNotTriedWithoutEnd — a bot of the other workspace
// posts in the room, tags nobody, and its event names no app id. Whatever Slack
// answers about it, the lookups are few and the receipt ends in a final state.
// (For a Slack that says nothing about it, see the kept posts below; for a post
// that tags a seat, TestUnprovenOutsideBotIsNotHeldBack.)
func TestSharedRoomOutsideBotIsNotTriedWithoutEnd(t *testing.T) {
	const mostTries = 6
	for _, tc := range []struct {
		name, user, answer string
		tries              int64
	}{
		{"Slack does not know the bot", "", `{"ok":false,"error":"bot_not_found"}`, 1},
		{"Slack shows a bot without an app", "", `{"ok":true,"bot":{"id":"B0OUTSIDE","name":"outside"}}`, 1},
		{"Slack refuses to show the bot", "", `{"ok":false,"error":"access_denied"}`, mostTries},
		{"Slack refuses, and the event names a user", "U0OUTBOT", `{"ok":false,"error":"team_access_not_granted"}`, mostTries},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, lookups, sweeps := newBotRoom(t, tc.answer)
			ts := "1700000000.000800"
			ev := botEvent("B0OUTSIDE", tc.user, "", ts, "", "hello", nil)
			if _, handled := h.admitViaHandler(t, ev, 0); !handled {
				t.Fatal("the room did not take the event")
			}
			h.wait()

			// The lookups are spread over half an hour: a fault of Slack that
			// passes in that time costs nobody a line.
			sweeps(29 * time.Minute)
			if got := lookups.n.Load(); tc.tries > 1 && got >= tc.tries {
				t.Errorf("all %d lookups were used up within 29 minutes", got)
			}
			sweeps(24 * time.Hour)

			r, err := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts})
			if err != nil || r == nil {
				t.Fatalf("receipt = %v, err %v", r, err)
			}
			if r.Status != ingressStatusNoDelivery || r.Reason != wakeReasonUnknownBot {
				t.Errorf("after a day and %d lookups the receipt is %q (%q), want %q (%q)",
					lookups.n.Load(), r.Status, r.Reason, ingressStatusNoDelivery, wakeReasonUnknownBot)
			}
			if got := lookups.n.Load(); got != tc.tries {
				t.Errorf("lookups in a day = %d, want %d", got, tc.tries)
			}
			if got := len(gc.sessionCalls()); got != 0 {
				t.Errorf("the outside bot woke %d session(s), want 0", got)
			}
		})
	}
}

// TestSharedRoomBotParkedByAnOlderAdapterEnds — a receipt that an adapter
// without the bound left parked comes to its end too.
func TestSharedRoomBotParkedByAnOlderAdapterEnds(t *testing.T) {
	h, _, _, sweeps := newBotRoom(t, `{"ok":false,"error":"access_denied"}`)
	origin := baseOrigin()
	raw, err := json.Marshal(botEvent("B0OUTSIDE", "", "", origin.TS, "", "hello", nil))
	if err != nil {
		t.Fatal(err)
	}
	created, _, err := h.receipts.Admit(&IngressReceipt{
		Origin: origin, Event: raw, Status: ingressStatusReceived, Reason: peerParkResolutionPending,
	})
	if err != nil || !created {
		t.Fatalf("admit: created=%v err=%v", created, err)
	}

	sweeps(24 * time.Hour)

	if r, _ := h.receipts.Get(origin); r == nil || r.Status != ingressStatusNoDelivery {
		t.Errorf("receipt is %v (%q) after a day, want %q", statusOf(r), reasonOf(r), ingressStatusNoDelivery)
	}
}

// noAnswers are the ways in which a lookup ends without a word about the bot:
// Slack is down, or it speaks of itself, of our token, or in a code that the
// adapter does not know.
var noAnswers = []struct{ name, body string }{
	{"503", ""},
	{"no JSON", "<html>be right back</html>"},
	{"internal_error", `{"ok":false,"error":"internal_error"}`},
	{"ratelimited", `{"ok":false,"error":"ratelimited"}`},
	{"team_added_to_org", `{"ok":false,"error":"team_added_to_org"}`},
	{"token_expired", `{"ok":false,"error":"token_expired"}`},
	{"an unknown code", `{"ok":false,"error":"a_code_of_tomorrow"}`},
}

const ollieShown = `{"ok":true,"bot":{"id":"B0OLLIE","app_id":"A0AAAAAA1","user_id":"` + botOllie + `"}}`

// TestSharedRoomUnnamedPostIsKeptWhileSlackIsDown — while Slack says nothing
// about a bot, nobody can tell a seat's bare post from an outside bot's. The post
// is kept, however many lookups fail, and the first answer decides: the seat's
// post wakes its reader once, and the outside bot's ends.
func TestSharedRoomUnnamedPostIsKeptWhileSlackIsDown(t *testing.T) {
	for i, down := range noAnswers {
		for j, bot := range []struct {
			name, id, text, answer, status string
			wakes                          int
			most                           int64 // lookups from the first answer on
		}{
			{"a seat's bot", "B0OLLIE", "<@" + botRiley + "> please review", ollieShown, ingressStatusDelivered, 1, 1},
			{"an outside bot", "B0OUTSIDE", "hello", `{"ok":false,"error":"bot_not_found"}`, ingressStatusNoDelivery, 0, 1},
			{"an outside bot that Slack refuses to show", "B0OUTSIDE", "hello", `{"ok":false,"error":"access_denied"}`,
				ingressStatusNoDelivery, 0, companyPeerRecoveryMaxAttempts},
		} {
			if i > 0 && j > 0 {
				continue // one kind of silence is enough for what an outside bot's answer does
			}
			t.Run(down.name+"/"+bot.name, func(t *testing.T) {
				h, gc, lookups, sweeps := newBotRoom(t, down.body)
				origin := baseOrigin()
				origin.TS = fmt.Sprintf("1700000000.0009%d%d", i, j)
				ev := botEvent(bot.id, "", "", origin.TS, humanRootTS,
					bot.text, delegationMetadata(fixtureNonce, humanRootTS))
				if _, handled := h.admitViaHandler(t, ev, 0); !handled {
					t.Fatal("the room did not take the event")
				}
				h.wait()

				sweeps(2 * time.Hour)
				r, _ := h.receipts.Get(origin)
				if r == nil || r.Status != ingressStatusReceived || r.Reason != peerParkResolutionPending {
					t.Errorf("after %d lookups without an answer the post is %v (%q), want it parked",
						lookups.n.Load(), statusOf(r), reasonOf(r))
				}
				if got := lookups.n.Load(); got <= companyPeerRecoveryMaxAttempts {
					t.Errorf("lookups in two hours without an answer = %d, want more than %d", got, companyPeerRecoveryMaxAttempts)
				}
				if got := len(gc.sessionCalls()); got != 0 {
					t.Errorf("sessions woken before Slack answered = %d, want 0", got)
				}

				lookups.answer.Store(bot.answer)
				before := lookups.n.Load()
				sweeps(2 * time.Minute)
				if got := len(gc.sessionCalls()); got != bot.wakes {
					t.Errorf("sessions woken at the first answer = %d, want %d", got, bot.wakes)
				}
				sweeps(2 * time.Hour)
				if r, _ = h.receipts.Get(origin); r == nil || r.Status != bot.status {
					t.Errorf("two hours after the first answer the post is %v (%q), want %q", statusOf(r), reasonOf(r), bot.status)
				}
				if got := lookups.n.Load() - before; got < 1 || got > bot.most {
					t.Errorf("lookups from the first answer on = %d, want 1 to %d", got, bot.most)
				}
				if got := len(gc.sessionCalls()); got != bot.wakes {
					t.Errorf("sessions woken in the end = %d, want %d", got, bot.wakes)
				}
			})
		}
	}
}

// TestOwnBotsLookupIsTriedUntilSlackAnswers — a post that names an app or a bot
// user of the directory, or whose author was proven before, is a seat's. However
// long Slack refuses the lookup, the post is kept, and it wakes its reader once
// when Slack answers.
func TestOwnBotsLookupIsTriedUntilSlackAnswers(t *testing.T) {
	for i, names := range []struct {
		name, user, app, profile string
		proven                   bool
	}{
		{name: "names its app", app: "A0AAAAAA1"},
		{name: "names its bot user", user: botOllie},
		{name: "names its bot user in the profile alone", profile: `{"user_id":"` + botOllie + `"}`},
		{name: "its author was proven before", proven: true},
	} {
		t.Run(names.name, func(t *testing.T) {
			h, gc, lookups, sweeps := newBotRoom(t, `{"ok":false,"error":"access_denied"}`)
			origin := baseOrigin()
			origin.TS = fmt.Sprintf("1700000000.00050%d", i)
			ev := botEvent("B0OLLIE", names.user, names.app, origin.TS, humanRootTS,
				"<@"+botRiley+"> please review", delegationMetadata(fixtureNonce, humanRootTS))
			if names.profile != "" {
				ev.BotProfile = json.RawMessage(names.profile)
			}
			if _, handled := h.admitViaHandler(t, ev, 0); !handled {
				t.Fatal("the room did not take the event")
			}
			h.wait()
			if names.proven {
				r, err := h.receipts.Get(origin)
				if err != nil || r == nil {
					t.Fatalf("receipt = %v, err %v", r, err)
				}
				r.ThreadParticipantAgent = "ollie"
				if err := h.receipts.Update(r); err != nil {
					t.Fatal(err)
				}
			}

			sweeps(24 * time.Hour)
			r, _ := h.receipts.Get(origin)
			if r == nil || r.Status != ingressStatusReceived || r.Reason != peerParkResolutionPending {
				t.Fatalf("a seat's post is %v (%q) after a day of refusals, want it parked", statusOf(r), reasonOf(r))
			}

			lookups.answer.Store(ollieShown)
			sweeps(2 * time.Minute)
			if got := len(gc.sessionCalls()); got != 1 {
				t.Errorf("sessions woken once Slack answered = %d, want 1", got)
			}
		})
	}
}

// TestEndedLookupsAreToldAsTheyWere — company-status reads a receipt over this
// listing. A post whose lookups are over says how many were refused and names no
// next one. This one tagged a seat and found no place under the hourly limit of
// outsideTagsPerHour. The way back is an operator's redrive: it looks the bot up again and
// delivers.
func TestEndedLookupsAreToldAsTheyWere(t *testing.T) {
	const refused = `{"ok":false,"error":"access_denied"}`
	for _, tc := range []struct {
		name, last string
		refusing   time.Duration // before Slack says the last word
		refusals   int
	}{
		{"six refusals", refused, time.Hour, companyPeerRecoveryMaxAttempts},
		{"three refusals, then Slack does not know the bot", `{"ok":false,"error":"bot_not_found"}`, 4 * time.Minute, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, lookups, sweeps := newBotRoom(t, refused)
			h.gw.cfg.seatTags.perHour = 0
			origin := baseOrigin()
			ev := botEvent("B0OLLIE", "", "", origin.TS, humanRootTS,
				"<@"+botRiley+"> please review", delegationMetadata(fixtureNonce, humanRootTS))
			if _, handled := h.admitViaHandler(t, ev, 0); !handled {
				t.Fatal("the room did not take the event")
			}
			h.wait()
			sweeps(tc.refusing)
			lookups.answer.Store(tc.last)
			sweeps(time.Hour)

			w := httptest.NewRecorder()
			h.gw.handleCompanyReceipts(w, httptest.NewRequest(http.MethodGet,
				"/internal/company/receipts?origin="+origin.TeamID+":"+origin.ChannelID+":"+origin.TS, nil))
			var listing struct {
				Receipts []adminReceiptView `json:"receipts"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil || len(listing.Receipts) != 1 {
				t.Fatalf("listing = %s, err %v", w.Body, err)
			}
			got := listing.Receipts[0]
			if got.Status != ingressStatusNoDelivery || got.Reason != wakeReasonHourlyTagLimit || got.RecoveryReason != peerParkResolutionPending {
				t.Errorf("receipt = %q (%q, recovery %q), want %q (%q, recovery %q)", got.Status, got.Reason, got.RecoveryReason,
					ingressStatusNoDelivery, wakeReasonHourlyTagLimit, peerParkResolutionPending)
			}
			if got.RecoveryAttempts != tc.refusals {
				t.Errorf("recovery_attempts = %d, want the %d refused lookups", got.RecoveryAttempts, tc.refusals)
			}
			if got.RecoveryNextAt != "" {
				t.Errorf("recovery_next_at = %q on a receipt that is done, want none", got.RecoveryNextAt)
			}

			sweeps(botInfoTTL) // Slack's last word is no longer remembered
			lookups.answer.Store(ollieShown)
			w = httptest.NewRecorder()
			h.gw.handleCompanyRedrive(w, httptest.NewRequest(http.MethodPost, "/internal/company/redrive",
				strings.NewReader(`{"receipt":"`+got.ID+`"}`)))
			h.wait()
			if w.Code != http.StatusOK || len(gc.sessionCalls()) != 1 {
				t.Errorf("redrive = %d %s, and it woke %d session(s), want 200 and 1", w.Code, w.Body, len(gc.sessionCalls()))
			}
		})
	}
}
