package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// company_outside_identity_test.go: all posts of one author are in one count,
// whichever of its ids they name, those of two authors in two, and the
// switchboard is known by a setting or by its own bot token.

// refuse makes Slack refuse to show the given bot.
func (r *outsideRoom) refuse(id string) {
	r.gw.authors = fakeAuthorResolver{byBot: r.gw.authors.(fakeAuthorResolver).byBot, refused: map[string]bool{id: true}}
}

// tag is a post that tags riley and names its author by the given ids only.
func tag(ts, bot, user, app string) slackMessageEvent {
	ev := botEvent(bot, user, app, ts, "", "<@"+botRiley+"> look", nil)
	ev.Subtype = "bot_message"
	return ev
}

// TestOneAuthorHasOneCount: Slack can send an app's post with its bot id alone and
// then refuse to say whose it is. Such a post counts with those that name the app
// in full, whichever came first, whatever id its entry in peer_bots.json has, and
// after a restart too.
func TestOneAuthorHasOneCount(t *testing.T) {
	full := func(ts string) slackMessageEvent { return tag(ts, outsideBot, outsideUser, outsideApp) }
	sparse := func(ts string) slackMessageEvent { return tag(ts, outsideBot, "", "") }
	for _, entry := range []string{`"app_id":"A0OUTSIDE"`, `"bot_user_id":"U0OUTSIDE"`, `"bot_id":"B0OUTSIDE"`, ""} {
		for _, order := range []struct {
			name        string
			first, last func(string) slackMessageEvent
		}{{"full posts first", full, sparse}, {"the bot id alone first", sparse, full}} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restart %t", cmpOr(entry, "not listed"), order.name, restart), func(t *testing.T) {
					r := newOutsideRoom(t)
					r.refuse(outsideBot)
					if entry != "" {
						r.list(entry)
					}
					limit, path := 3, filepath.Join(t.TempDir(), "seats.json")
					if strings.Contains(entry, "app_id") && !restart || strings.Contains(entry, "bot_user_id") && restart {
						limit = outsideTagsPerHour // the real one takes time
					}
					open := func() {
						r.gw.cfg.seatTags = loadPeerBotTags(path, limit, r.alarms.send, func() time.Time { return r.clock })
					}
					open()
					for n := range limit {
						r.want(order.first(limitTS(n)), "riley")
					}
					if restart {
						open()
					}
					r.want(order.last(limitTS(limit)), "")
					r.wantEnded(limitTS(limit), wakeReasonHourlyTagLimit)
					if got := r.alarms.snapshot(); len(got) != 1 || got[0].Admitted != limit {
						t.Errorf("alarms = %+v, want one that counts %d tags", got, limit)
					}
				})
			}
		}
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TestIDsOfAWithheldPostBelongTogetherToo: the post that names all the ids can be
// the one that finds no place. From then on a post under any of them has none.
func TestIDsOfAWithheldPostBelongTogetherToo(t *testing.T) {
	r := newOutsideRoom(t)
	r.gw.cfg.seatTags.perHour = 1
	r.want(tag(limitTS(0), outsideBot, "", ""), "riley")
	r.want(tag(limitTS(1), outsideBot, outsideUser, outsideApp), "")
	r.want(tag(limitTS(2), "B0HOOK", "", outsideApp), "")
	r.wantEnded(limitTS(2), wakeReasonHourlyTagLimit)
}

// TestIDsOfAnEntryBelongTogether: an entry in peer_bots.json that has several ids
// says that they are one app's, also when no post ever names two of them.
func TestIDsOfAnEntryBelongTogether(t *testing.T) {
	r := newOutsideRoom(t)
	r.refuse(outsideBot)
	r.list(`"bot_id":"B0OUTSIDE","bot_user_id":"U0OUTSIDE"`)
	r.gw.cfg.seatTags.perHour = 1
	r.want(tag(limitTS(0), outsideBot, "", ""), "riley")
	r.want(tag(limitTS(1), "", outsideUser, ""), "")
	r.wantEnded(limitTS(1), wakeReasonHourlyTagLimit)
}

// TestAgentOfAnotherRoomIsOneAuthorWithoutSlacksWord: an agent that is no member
// of the room is counted once, also when Slack does not say that a bot id is its.
func TestAgentOfAnotherRoomIsOneAuthorWithoutSlacksWord(t *testing.T) {
	r := newOutsideRoom(t)
	r.addDrew()
	r.gw.cfg.seatTags.perHour = 1
	r.want(drewPost(limitTS(0), ""), "riley")
	r.refuse("B0DREW")
	r.want(tag(limitTS(1), "B0DREW", "", ""), "")
	r.wantEnded(limitTS(1), wakeReasonHourlyTagLimit)
}

// TestTwoAuthorsHaveTwoCounts: a bot user that a post names tells its author from
// others, and an agent never counts with a bot, whatever its name reads like. Only
// posts that name no bot, app or bot user share one count.
func TestTwoAuthorsHaveTwoCounts(t *testing.T) {
	byProfile := func(ts, user string) slackMessageEvent {
		ev := tag(ts, "", "", "")
		ev.BotProfile = json.RawMessage(`{"user_id":"` + user + `"}`)
		return ev
	}
	r := newOutsideRoom(t)
	r.gw.cfg.seatTags.perHour = 1
	r.want(tag(limitTS(0), "", "U0ONE", ""), "riley")
	r.want(tag(limitTS(1), "", "U0TWO", ""), "riley")
	r.want(byProfile(limitTS(2), "U0THREE"), "riley")
	r.want(byProfile(limitTS(3), "U0TWO"), "")

	nobody := tag(limitTS(4), "", "", "")
	r.want(nobody, "riley")
	nobody.TS = limitTS(5)
	r.want(nobody, "")
	r.wantEnded(nobody.TS, wakeReasonHourlyTagLimit)

	r = newOutsideRoom(t)
	r.gw.cfg.seatTags.perHour = 1
	r.addAgent(noTagAuthorID)
	r.want(tag(limitTS(6), "", "", ""), "riley")
	r.want(drewPost(limitTS(7), ""), "riley") // by the agent of that name
	r.want(drewPost(limitTS(8), ""), "")
}

// TestPersonWhoseTokenAnAppUsesConnectsNothing: an app can post with a person's
// token, and its post then names that person beside the app's own ids. Two apps of
// one person are two authors.
func TestPersonWhoseTokenAnAppUsesConnectsNothing(t *testing.T) {
	r := newOutsideRoom(t)
	r.gw.cfg.seatTags.perHour = 1
	r.want(tag(limitTS(0), "B0ONE", "U0HUMAN01", "A0ONE"), "riley")
	r.want(tag(limitTS(1), "B0TWO", "U0HUMAN01", "A0TWO"), "riley")
	r.want(tag(limitTS(2), "B0ONE", "", ""), "")
}

// TestAppsNameNeverStandsForThePersonWhoseTokenItUses: such a post tags a seat and
// that person, in a thread where the person wrote before. In the seat's reminder the
// app's line is the app's, and the person's line and tag are the person's.
func TestAppsNameNeverStandsForThePersonWhoseTokenItUses(t *testing.T) {
	const person, earlier = "U0HUMAN01", "I will ask around"
	for _, tc := range []struct {
		name, profile string // what the post says of its app
		id            string // where the app's name is kept
	}{
		{"the post names the app's bot user", `{"id":"B0ONE","app_id":"A0ONE","user_id":"U0ONE","name":"Example App"}`, "U0ONE"},
		{"the post names the app alone", `{"id":"B0ONE","app_id":"A0ONE","name":"Example App"}`, "B0ONE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOutsideRoom(t)
			r.gw.cfg.slackBotToken, r.gw.cfg.userNames = "made-up", newUserNameCache()
			r.gw.cfg.userNames.put(person, "Ada", time.Now(), time.Hour)
			r.gw.hydrate = func(CompanyMessage) companyHydration {
				return companyHydration{RootProvenance: "human", ContextStatus: companyContextAvailable,
					Root: &companyHydrationRoot{TS: limitTS(0), User: person, Text: earlier}}
			}
			ev := tag(limitTS(1), "B0ONE", person, "A0ONE")
			ev.ThreadTS, ev.Text, ev.BotProfile = limitTS(0), "<@"+botRiley+"> <@"+person+"> asks", json.RawMessage(tc.profile)
			r.want(ev, "riley")
			body := r.gc.sessionCalls()[0].body
			for _, want := range []string{"- unlisted bot Example App (agent, peer_input): ", "@riley @Ada asks", "Ada: " + earlier} {
				if !strings.Contains(body, want) {
					t.Errorf("the reminder lacks %q:\n%s", want, body)
				}
			}
			var kept companyHydration
			if err := json.Unmarshal(r.receipt(ev.TS).Hydration, &kept); err != nil {
				t.Fatal(err)
			}
			if kept.AuthorID != tc.id || kept.Names[person] != "Ada" {
				t.Errorf("author = %q, names = %v, want the app under %s and the person under the person's own id", kept.AuthorID, kept.Names, tc.id)
			}
		})
	}
}

// slackSays answers auth.test for the switchboard's token, and fails while down.
type slackSays struct {
	down  atomic.Bool
	asked atomic.Int32
}

func (s *slackSays) RoundTrip(req *http.Request) (*http.Response, error) {
	s.asked.Add(1)
	body := `{"ok":true,"team_id":"` + testTeamID + `","user_id":"` + selfSwitchboard + `","bot_id":"B0SWITCH"}`
	if s.down.Load() || !strings.HasSuffix(req.URL.Path, "/auth.test") || req.Header.Get("Authorization") != "Bearer made-up" {
		body = `{"ok":false,"error":"internal_error"}`
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// newUnsetRoom is a room of a city that sets neither SLACK_APP_ID nor
// SLACK_SWITCHBOARD_BOT_USER_ID, and has no receipt yet.
func newUnsetRoom(t *testing.T) (*outsideRoom, *slackSays) {
	t.Helper()
	r, slack := newOutsideRoom(t), &slackSays{}
	r.gw.slackToken, r.gw.slackClient = "made-up", &http.Client{Transport: slack}
	r.knowBot("B0SWITCH", selfSwitchboard, switchboardApp)
	return r, slack
}

// TestSwitchboardIsKnownWithoutSettingsAndReceipts: the very first event is an
// agent's copy of a line that the switchboard posted, with a tag of a seat. The
// adapter's own bot token says whose line it is, by any id that the line has.
func TestSwitchboardIsKnownWithoutSettingsAndReceipts(t *testing.T) {
	const seatApp = "A0AAAAAA1"
	for _, tc := range []struct {
		name, bot, user, app string
		refused              bool // Slack says whose the token is, and does not show the bot
	}{
		{"its bot and app", "B0SWITCH", "", switchboardApp, false},
		{"its bot alone", "B0SWITCH", "", "", false},
		{"its app, another bot", "B0HOOK", "", switchboardApp, false},
		{"its bot user, another bot", "B0HOOK", selfSwitchboard, "", false},
		{"its bot and app, and Slack does not show the bot", "B0SWITCH", "", switchboardApp, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newUnsetRoom(t)
			if tc.refused {
				r.refuse("B0SWITCH")
			}
			r.gw.startSwitchboard(t.Context())
			ev := tag(limitTS(0), tc.bot, tc.user, tc.app)
			r.copyBy(seatApp, ev)
			r.wantEnded(ev.TS, wakeReasonCompanySelf)
			if calls := r.gc.sessionCalls(); len(calls) != 0 {
				t.Errorf("the switchboard's own tag woke %+v", calls)
			}
			r.copyBy(seatApp, outsidePost(limitTS(1), "", "<@"+botRiley+"> look"))
			r.wantPeerInput(limitTS(1), "riley")
		})
	}
}

// TestUnknownSwitchboardIsToldAtTheStart: Slack does not answer at the start. The
// log names the setting to give, unless one is given, and the adapter goes on
// asking until it knows.
func TestUnknownSwitchboardIsToldAtTheStart(t *testing.T) {
	r, slack := newUnsetRoom(t) // outside of the bubble: its server waits on the network
	slack.down.Store(true)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r.gw.startSwitchboard(ctx)
		if log := r.logs(); !strings.Contains(log, "WARN: company: which app is the switchboard is not known") || !strings.Contains(log, "Set SLACK_APP_ID") {
			t.Errorf("the start does not name the setting:\n%s", log)
		}
		time.Sleep(3 * installCheckMaxArmRetry)
		slack.down.Store(false)
		time.Sleep(2 * installCheckMaxArmRetry)
		if got := r.gw.switchboard.Load(); got == nil || *got != (switchboardIDs{App: switchboardApp, User: selfSwitchboard, Bot: "B0SWITCH"}) {
			t.Fatalf("switchboard = %+v after Slack answered", got)
		}
		asked := slack.asked.Load()
		time.Sleep(10 * installCheckMaxArmRetry)
		if slack.asked.Load() != asked {
			t.Error("the adapter asks on although it knows")
		}
	})
	t.Run("a setting names it", func(t *testing.T) {
		r, slack := newUnsetRoom(t)
		slack.down.Store(true)
		r.gw.cfg.slackAppID = switchboardApp
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r.gw.startSwitchboard(ctx)
		if strings.Contains(r.logs(), "WARN") {
			t.Errorf("the start warns although a setting names the switchboard:\n%s", r.logs())
		}
	})
}

// TestReceivingAppIsNotTheSwitchboard: another app of the city gets the room's
// events too, and a receipt of one is kept. Its own tag of a seat still reaches the
// seat, in an agent's copy and in its own.
func TestReceivingAppIsNotTheSwitchboard(t *testing.T) {
	const persona, seatApp = "A0PERSONA", "A0AAAAAA1"
	for _, first := range []string{seatApp, persona} {
		t.Run("the copy of "+first+" first", func(t *testing.T) {
			r, _ := newUnsetRoom(t)
			r.gw.startSwitchboard(t.Context())
			r.copyBy(persona, limitHuman(limitTS(50), "", "<@"+botOllie+"> hello"))
			ev := tag(limitTS(0), "B0PERSONA", "U0PERSONA", persona)
			r.copyBy(first, ev)
			r.wantPeerInput(ev.TS, "riley")
		})
	}
}
