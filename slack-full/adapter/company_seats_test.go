package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every seat with an app of its own, and the mayor's: a direct message, a thread
// reply in one and a mention in a room keep the same rule (gp-stu6i).

var seatNames = []string{"cards", "boxes", "boxes-intake", "fleet", "mayor"}

type seatHarness struct {
	*personRetryHarness
	gc   *pasteGC
	acks *ackSpy
}

func seatApp(seat string) string { return fmt.Sprintf("A0SEAT%04d", slices.Index(seatNames, seat)+1) }
func seatBot(seat string) string { return fmt.Sprintf("U0SEAT%04d", slices.Index(seatNames, seat)+1) }

// newSeatHarness is a gateway for all seats in one room and in direct messages.
// Each seat's session bears the seat's name.
func newSeatHarness(t *testing.T) *seatHarness {
	t.Helper()
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	df, bf := baseDirectoryFile(), baseBindingsFile()
	df.Agents, bf.Bindings = nil, nil
	room := df.Rooms[0]
	room.Members, room.AmbientWake, room.MentionWake = seatNames, nil, seatNames
	df.Rooms = []CompanyRoom{room}
	apps, dms := agentAppsFile{SchemaVersion: 1}, dmBindingsFile{SchemaVersion: 1}
	secrets := filepath.Join(t.TempDir(), "secrets")
	if err := os.Mkdir(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, seat := range seatNames {
		df.Agents = append(df.Agents, CompanyAgent{Name: seat, AppID: seatApp(seat), BotUserID: seatBot(seat)})
		bf.Bindings = append(bf.Bindings, CompanyBinding{Room: room.Name, Agent: seat, Session: seat})
		apps.AgentApps = append(apps.AgentApps, AgentApp{TeamID: testTeamID, APIAppID: seatApp(seat), SigningSecret: seat + "-secret"})
		dms.DMBindings = append(dms.DMBindings, DMBinding{Agent: seat, Session: seat})
		if err := os.WriteFile(filepath.Join(secrets, "bot-token-"+seat+".txt"), []byte("xoxb-"+seat), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := &personRetryHarness{companyHarness: newCompanyHarness(t, srv.URL, &df, &bf, 4), clock: time.Now().UTC().Truncate(time.Second)}
	h.looks, h.gw.assumeRead = true, false
	h.gw.now, h.gw.cfg.cityPath, h.gw.slackToken, h.gw.secretsDir = h.now, t.TempDir(), "xoxb-switchboard", secrets
	h.gw.agentApps, h.gw.dmBindStore = loadAgentAppsStore(t, h.companyHarness, apps), loadDMBindingsStore(t, h.companyHarness, dms)
	h.gw.hydrateDM = func(string, CompanyMessage) companyHydration {
		return companyHydration{RootProvenance: companyRootProvenanceVerified, ContextStatus: companyContextAvailable}
	}
	gc.now, gc.start = h.now, h.clock
	acks := &ackSpy{}
	wireAckSpy(h.companyHarness, acks)
	h.openBarrier()
	return &seatHarness{h, gc, acks}
}

// tell writes a line to a seat, now: "direct message", "thread reply in a direct
// message" or "room".
func (h *seatHarness) tell(t *testing.T, seat, how, text string) ReceiptOrigin {
	t.Helper()
	ts := slackTSFromTime(h.now())
	if how == "room" {
		origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts}
		if w, handled := h.admitViaHandler(t, humanMessage(ts, "<@"+seatBot(seat)+"> "+text), 0); !handled || w.Code != http.StatusOK {
			t.Fatalf("admit: handled=%v status=%d", handled, w.Code)
		}
		h.wait()
		return origin
	}
	ev := dmMessage("U0HUMAN01", ts, text)
	if how != "direct message" {
		ev.ThreadTS = slackTSFromTime(h.now().Add(-time.Hour))
	}
	if w, handled := admitDMViaHandler(t, h.companyHarness, ev, seatApp(seat), 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("admit: handled=%v status=%d", handled, w.Code)
	}
	h.wait()
	return dmOrigin(ts)
}

// reactions lists what was done to the reactions of one message.
func (h *seatHarness) reactions(origin ReceiptOrigin) string {
	calls, _ := h.acks.snapshot()
	var out []string
	for _, c := range calls {
		if c.ts == origin.TS {
			out = append(out, strings.TrimPrefix(c.method, "reactions.")+" "+c.name)
		}
	}
	return strings.Join(out, ", ")
}

// given lists the lines a seat's present session was given, by the words told.
func (h *seatHarness) given(seat string, texts ...string) (out []string) {
	h.gc.mu.Lock()
	defer h.gc.mu.Unlock()
	for _, e := range h.gc.entries[seat] {
		for _, text := range texts {
			if strings.Contains(e.text, text) {
				out = append(out, text)
			}
		}
	}
	return out
}

// One line lives through both losses: it comes between two sessions of the seat,
// and the next session ends with the line in its queue. The one after reads it,
// before a newer line and once. The eyes come when a live session has the line.
func TestEverySeatKeepsAnUnreadLine(t *testing.T) {
	for _, seat := range seatNames {
		for _, how := range []string{"direct message", "thread reply in a direct message", "room"} {
			t.Run(seat+", "+how, func(t *testing.T) {
				t.Parallel()
				h := newSeatHarness(t)
				h.gc.leave()
				older := h.tell(t, seat, how, "the older line")
				h.sweepAfter(time.Minute)
				h.mustNotBeDelivered(t, "between two sessions", older)
				if got := h.reactions(older); got != "" {
					t.Fatalf("no session is live, reactions = %q", got)
				}

				h.gc.handoff(h.now())
				h.gc.typedAway(2)
				h.sweepAfter(time.Minute)
				h.sweepAfter(time.Minute)
				h.mustNotBeDelivered(t, "in the next session's queue", older)
				if got := h.reactions(older); got != "add eyes" {
					t.Fatalf("a live session has the line in its queue, reactions = %q, want the eyes", got)
				}

				h.gc.handoff(h.now())
				h.gc.mu.Lock()
				h.gc.working = false
				h.gc.mu.Unlock()
				h.advance(time.Second)
				newer := h.tell(t, seat, how, "the newer line")
				for i := 0; i < 8; i++ {
					h.sweepAfter(time.Minute)
				}
				for name, origin := range map[string]ReceiptOrigin{"older": older, "newer": newer} {
					if got := h.status(t, origin); got != ingressStatusDelivered {
						t.Errorf("the %s line = %q, want delivered", name, got)
					}
				}
				if got := h.given(seat, "the older line", "the newer line"); !slices.Equal(got, []string{"the older line", "the newer line"}) {
					t.Errorf("the seat's session was given %v, want the older line and then the newer one", got)
				}
				if got := h.reactions(older); got != "add eyes, remove eyes, add white_check_mark" {
					t.Errorf("reactions on the older line = %q", got)
				}
				for _, other := range h.gc.sessions {
					if other != seat {
						t.Errorf("a line went to %q", other)
					}
				}
			})
		}
	}
}

// The eyes say that a live session has the line. They come at once when it is
// typed behind a running turn, again when Slack did not take them, and not for a
// line gc refused.
func TestEyesSayThatALiveSessionHasTheLine(t *testing.T) {
	t.Run("behind a turn", func(t *testing.T) {
		h := newSeatHarness(t)
		h.gc.typedAway(1)
		origin := h.tell(t, "cards", "direct message", "are you there")
		h.mustNotBeDelivered(t, "in the middle of the turn", origin)
		if got := h.reactions(origin); got != "add eyes" {
			t.Fatalf("reactions = %q, want the eyes at once", got)
		}
	})
	t.Run("Slack was busy", func(t *testing.T) {
		h := newSeatHarness(t)
		h.gc.typedAway(1)
		busy := true
		h.acks.outcome = func(string, string) ackOutcome {
			if busy {
				return ackUnchanged
			}
			return ackSuccess
		}
		origin := h.tell(t, "cards", "direct message", "are you there")
		busy = false
		h.sweepAfter(time.Minute)
		h.sweepAfter(time.Minute)
		if got := h.reactions(origin); got != "add eyes, add eyes" {
			t.Fatalf("reactions = %q, want a second try and no third", got)
		}
	})
	t.Run("gc refused it", func(t *testing.T) {
		h := newSeatHarness(t)
		h.gc.refuse = func(int, string, string) string { return refusedHooksRunning }
		origin := h.tell(t, "cards", "direct message", "are you there")
		h.sweepAfter(time.Minute)
		if got := h.reactions(origin); got != "" {
			t.Fatalf("reactions = %q, want none: no session has the line", got)
		}
	})
	t.Run("it ended before any session had it", func(t *testing.T) {
		h := newSeatHarness(t)
		h.gc.refuse = func(int, string, string) string { return "session is closed: example" }
		h.acks.replyFail = true
		origin := h.tell(t, "cards", "direct message", "are you there")
		h.sweepAfter(time.Minute)
		if _, replies := h.acks.snapshot(); len(replies) != 2 {
			t.Fatalf("%d replies tried, want a second one after the first failed", len(replies))
		}
		h.acks.mu.Lock()
		h.acks.replyFail = false
		h.acks.mu.Unlock()
		h.sweepAfter(time.Minute)
		h.sweepAfter(time.Minute)
		if _, replies := h.acks.snapshot(); len(replies) != 3 {
			t.Fatalf("%d replies tried, want one that went out and no more", len(replies))
		}
		if got := h.reactions(origin); !strings.HasPrefix(got, "add warning") || strings.Contains(got, "eyes") {
			t.Fatalf("reactions = %q, want the warning sign and never the eyes", got)
		}
	})
}
