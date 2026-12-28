package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// company_seat_room_test.go: a directory room is heard by whichever of our apps
// sits in it (gp-0c48l). Its row may list a seat whose own app is there without
// the switchboard's, and the room's lines still reach that seat, once. Every
// line here comes in as Slack sends it: the seat's copy signed over HTTP, the
// switchboard's down its socket.

const (
	seatRoomRoot       = "1700000000.005000"
	seatRoomMayor      = "mayor-session"
	plantedSwitchboard = "xoxb-planted-switchboard-token"
	plantedOllie       = "xoxb-planted-ollie-token"
)

// roomSlack is the stand-in for Slack: a channel answers only the tokens of the
// apps that sit in it.
type roomSlack struct {
	mu    sync.Mutex
	in    map[string][]string // channel -> tokens of the apps in it
	calls []string            // token|method|channel
	posts []string            // text of every chat.postMessage taken
}

func newRoomSlack(t *testing.T, in map[string][]string) *roomSlack {
	t.Helper()
	s := &roomSlack{in: in}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	prev := slackAPIBase
	slackAPIBase = srv.URL
	t.Cleanup(func() { slackAPIBase = prev })
	return s
}

func (s *roomSlack) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	method := strings.TrimPrefix(r.URL.Path, "/")
	raw, _ := io.ReadAll(r.Body)
	args := r.URL.Query()
	if form, err := url.ParseQuery(string(raw)); err == nil && args.Get("channel") == "" {
		args = form
	}
	var body struct{ Channel, Text string }
	_ = json.Unmarshal(raw, &body)
	channel := body.Channel
	if channel == "" {
		channel = args.Get("channel")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, token+"|"+method+"|"+channel)
	w.Header().Set("Content-Type", "application/json")
	if channel != "" && !slices.Contains(s.in[channel], token) {
		_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
		return
	}
	switch method {
	case "conversations.replies":
		_, _ = fmt.Fprintf(w, `{"ok":true,"messages":[{"type":"message","ts":%q,"user":"U0HUMAN01","text":"the root of it"}]}`, args.Get("ts"))
	case "conversations.history":
		_, _ = w.Write([]byte(`{"ok":true,"messages":[{"type":"message","ts":"1700000000.004999","user":"U0HUMAN02","text":"an earlier line of the room"}]}`))
	case "chat.postMessage":
		s.posts = append(s.posts, body.Text)
		_, _ = w.Write([]byte(`{"ok":true,"ts":"1700000009.000001"}`))
	case "reactions.add", "reactions.remove":
		_, _ = w.Write([]byte(`{"ok":true}`))
	default:
		_, _ = w.Write([]byte(`{"ok":false,"error":"unknown_method"}`))
	}
}

// tokensOf lists the tokens that called method in channel, in order.
func (s *roomSlack) tokensOf(method, channel string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.calls {
		if token, ok := strings.CutSuffix(c, "|"+method+"|"+channel); ok {
			out = append(out, token)
		}
	}
	return out
}

// seatRoom is one install: ollie's and riley's apps, the switchboard's socket,
// and the live hydration, marks and stores.
type seatRoom struct {
	*companyHarness
	t     *testing.T
	gc    *fakeGC
	slack *roomSlack
	rig   *switchboardRig
	n     int
}

func newSeatRoom(t *testing.T, in map[string][]string, bindings ...mentionOnlyBinding) *seatRoom {
	t.Helper()
	h, gc, _ := setupDM(t)
	h.gw.secretsDir = writeTokenFile(t, "ollie", plantedOllie, 0o700, 0o600)
	s := &seatRoom{companyHarness: h, t: t, gc: gc, slack: newRoomSlack(t, in)}
	if len(bindings) > 0 {
		withMentionOnlyLane(t, h, bindings...)
	}
	s.wire()
	return s
}

// wire gives the gateway what the live adapter gives it, and builds the events
// handler over it: at the start, and again after a restart.
func (s *seatRoom) wire() {
	s.t.Helper()
	g := s.gw
	g.slackToken, g.cfg.slackAppID = plantedSwitchboard, switchAppID
	client := &http.Client{Timeout: 5 * time.Second}
	g.hydrate = func(msg CompanyMessage) companyHydration { return fetchCompanyHydration(g.slackToken, client, msg) }
	g.hydrateDM = func(token string, msg CompanyMessage) companyHydration {
		return fetchCompanyHydration(token, client, msg)
	}
	g.reactHookTok = func(token, method, channel, ts, name string) ackOutcome {
		return slackReact(client, token, method, channel, ts, name)
	}
	g.replyHookTok = func(token, channel, threadTS, text string) bool {
		_, err := postMessageWithClient(client, token, slackPostMessageReq{Channel: channel, ThreadTS: threadTS, Text: text})
		return err == nil
	}
	g.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0AAAAAA1": {UserID: "U0AAAAAA1", AppID: ollieAppID},
		"B0AAAAAA2": {UserID: "U0AAAAAA2", AppID: rileyAppID},
	}}
	s.rig = newSwitchboardRig(s.t, s.companyHarness, s.gc.server.URL, nil, switchAppID)
	s.openBarrier()
}

// restart models an adapter that stops and starts over the same folder.
func (s *seatRoom) restart() {
	s.t.Helper()
	old := s.gw
	s.reopen(s.t, s.gc.server.URL, 8)
	setFixedClock(s.companyHarness)
	s.gw.agentApps, s.gw.dmBindStore, s.gw.secretsDir, s.gw.visibleAcks = old.agentApps, old.dmBindStore, old.secretsDir, old.visibleAcks
	s.gw.cfg.mentionOnly, s.gw.cfg.ownThreads, s.gw.cfg.handlePrefix = old.cfg.mentionOnly, old.cfg.ownThreads, old.cfg.handlePrefix
	s.gw.cfg.mentionOnlyDeliveries, s.gw.cfg.channelClaims = newMentionOnlyDeliveryLog(), newEventDedupCache(time.Minute)
	s.wire()
}

func roomLine(channel, ts, thread, text string) map[string]any {
	m := sbMessage(channel, "channel", "U0HUMAN01", ts, text)
	if thread != "" {
		m["thread_ts"] = thread
	}
	return m
}

// seat sends the copy of one seat's own app, switchboard that of the main one.
func (s *seatRoom) seat(appID, secret, botUser string, event map[string]any) {
	s.t.Helper()
	s.n++
	if code := s.rig.signed(s.t, secret, sbEnvelope(s.t, appID, fmt.Sprintf("EvSeat%d", s.n), botUser, event)); code != http.StatusOK {
		s.t.Fatalf("the seat's copy was answered %d, want 200", code)
	}
}

func (s *seatRoom) ollie(event map[string]any) {
	s.t.Helper()
	s.seat(ollieAppID, "ollie-secret", "U0AAAAAA1", event)
}

func (s *seatRoom) switchboard(event map[string]any) {
	s.t.Helper()
	s.n++
	id := fmt.Sprintf("EvMain%d", s.n)
	if out := s.rig.socket(s.t, id, sbEnvelope(s.t, switchAppID, id, sbBotUser, event), 0); !out.acked || out.status != http.StatusOK {
		s.t.Fatalf("the switchboard's copy: %+v, want acked 200", out)
	}
}

// got lists what each session was given, by session, in order.
func (s *seatRoom) got() map[string][]string {
	s.t.Helper()
	s.wait()
	out := map[string][]string{}
	for _, c := range s.gc.sessionCalls() {
		_, rest, _ := strings.Cut(c.path, "/session/")
		name := strings.TrimSuffix(rest, "/messages")
		out[name] = append(out[name], c.body)
	}
	if n := s.gc.inboundCalls(); n != 0 {
		out["the old path"] = make([]string, n)
	}
	return out
}

func (s *seatRoom) wantOnly(session string, n int) string {
	s.t.Helper()
	got := s.got()
	if len(got) != 1 || len(got[session]) != n {
		counts := map[string]int{}
		for k, v := range got {
			counts[k] = len(v)
		}
		s.t.Fatalf("deliveries = %v, want %d to %s and nothing else", counts, n, session)
	}
	return got[session][n-1]
}

// ---- a room that holds only the seat's app ----------------------------------

func TestSeatRoomLineReachesTheSeatWithoutTheSwitchboard(t *testing.T) {
	for _, tc := range []struct{ name, channel, session string }{
		{"a room of the directory", testChannelID, "ollie-main"},
		{"a room no row names", "C0SEATOPEN", "ollie"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSeatRoom(t, map[string][]string{tc.channel: {plantedOllie}})
			line := roomLine(tc.channel, "1700000000.005001", seatRoomRoot, "is the report ready?")
			s.ollie(line)
			s.ollie(line) // Slack sends again what it thinks was not acknowledged
			body := s.wantOnly(tc.session, 1)
			for _, want := range []string{"is the report ready?", "ts=1700000000.005001", "thread=" + seatRoomRoot, tc.channel, "an earlier line of the room"} {
				if !strings.Contains(body, want) {
					t.Errorf("the reminder lacks %q:\n%s", want, body)
				}
			}
		})
	}
}

// ---- a room with both apps --------------------------------------------------

// Whichever copy comes first, the seat gets the line once and gets the very
// bytes it gets where the switchboard hears the room alone.
func TestSeatRoomBothAppsDeliverOneLineOnce(t *testing.T) {
	line := roomLine(testChannelID, "1700000000.005010", seatRoomRoot, "is the report ready?")
	run := func(t *testing.T, copies ...string) string {
		s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard, plantedOllie}})
		for _, c := range copies {
			if c == "seat" {
				s.ollie(line)
			} else {
				s.switchboard(line)
			}
		}
		return s.wantOnly("ollie-main", 1)
	}
	today := run(t, "switchboard")
	for _, copies := range [][]string{{"seat", "switchboard"}, {"switchboard", "seat"}, {"seat", "switchboard", "seat", "switchboard"}} {
		t.Run(strings.Join(copies, ", "), func(t *testing.T) {
			if got := run(t, copies...); got != today {
				t.Errorf("the seat's reminder changed:\n%s\nwant:\n%s", got, today)
			}
		})
	}
}

// What the switchboard's own copy does beside the seat's delivery stays as it
// is: a session that listens for tags of the switchboard gets the same bytes,
// whichever copy came first, and the seat's copy alone never wakes it.
func TestSeatRoomLeavesTheMentionOnlySessionAsItWas(t *testing.T) {
	mayor := mentionOnlyBinding{SessionID: seatRoomMayor, SessionName: "mayor", Handle: "mayor"}
	for _, tc := range []struct{ name, text string }{
		{"the switchboard is tagged", "<@" + sbBotUser + "> can you look?"},
		{"the seat is tagged", "<@U0AAAAAA1> can you look?"},
		{"nobody is tagged", "can you look?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := roomLine(testChannelID, "1700000000.005020", "", tc.text)
			run := func(copies ...string) map[string][]string {
				s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard, plantedOllie}}, mayor)
				for _, c := range copies {
					if c == "seat" {
						s.ollie(line)
					} else {
						s.switchboard(line)
					}
					s.wait()
				}
				return s.got()
			}
			today := run("switchboard")
			for _, copies := range [][]string{{"seat", "switchboard"}, {"switchboard", "seat"}} {
				got := run(copies...)
				for _, session := range []string{seatRoomMayor, "ollie-main", "the old path"} {
					if !slices.Equal(got[session], today[session]) {
						t.Errorf("%v: %s was given %q, want %q", copies, session, got[session], today[session])
					}
				}
			}
			if got := run("seat"); len(got[seatRoomMayor]) != 0 {
				t.Errorf("the seat's copy alone reached the mention-only session: %q", got[seatRoomMayor])
			}
		})
	}
}

// The switchboard's first copy is a new arrival also when the seat's copy made
// the receipt: its quick reaction and its timing are asked for as before. A
// second copy of its own is a repeat, and the seat's copy asks for neither.
func TestSeatRoomSwitchboardCopyStaysANewArrival(t *testing.T) {
	for _, tc := range []struct {
		copies []string
		want   int
	}{
		{[]string{"switchboard", "switchboard"}, 1},
		{[]string{"seat", "switchboard", "switchboard"}, 1},
		{[]string{"switchboard", "seat", "switchboard"}, 1},
		{[]string{"seat", "seat"}, 0},
	} {
		t.Run(strings.Join(tc.copies, ", "), func(t *testing.T) {
			s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard, plantedOllie}})
			inputs := captureArrivalInputs(t, &s.gw.cfg)
			line := roomLine(testChannelID, slackTimestamp(time.Now()), "", "<@U0AAAAAA1> is the report ready?")
			for _, c := range tc.copies {
				if c == "seat" {
					s.ollie(line)
				} else {
					s.switchboard(line)
				}
			}
			s.wait()
			got := 0
			for quiet := time.After(300 * time.Millisecond); ; {
				select {
				case <-inputs:
					got++
					continue
				case <-quiet:
				}
				break
			}
			if got != tc.want {
				t.Errorf("new arrivals = %d, want %d", got, tc.want)
			}
		})
	}
}

// The switchboard's copy leaves its intent on the receipt before it is
// acknowledged, so a stop right after that loses no tag of the switchboard.
func TestSeatRoomSwitchboardTagSurvivesAStop(t *testing.T) {
	mayor := mentionOnlyBinding{SessionID: seatRoomMayor, SessionName: "mayor", Handle: "mayor"}
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard, plantedOllie}}, mayor)
	s.gw.mentionOnlyLaneStart = func() bool { return false } // the process ends here
	line := roomLine(testChannelID, "1700000000.005030", "", "<@"+sbBotUser+"> can you look?")
	s.ollie(line)
	s.switchboard(line)
	if got := s.got(); len(got[seatRoomMayor]) != 0 {
		t.Fatalf("the lane ran although the process had ended: %v", got)
	}
	s.restart()
	replays, err := s.gw.mentionOnlyReplays()
	if err != nil {
		t.Fatal(err)
	}
	s.gw.replayMentionOnly(replays)
	if got := s.got(); len(got[seatRoomMayor]) != 1 || len(got["ollie-main"]) > 1 {
		t.Fatalf("after the restart: %d deliveries to the mention-only session and %d to the seat, want 1 and at most 1", len(got[seatRoomMayor]), len(got["ollie-main"]))
	}
}

// ---- nothing is lost, nothing comes twice -------------------------------------

// A restart between the acknowledgement and the delivery, and one between the
// two apps' copies: the seat still gets the line, once.
func TestSeatRoomLineSurvivesARestart(t *testing.T) {
	line := roomLine(testChannelID, "1700000000.005040", seatRoomRoot, "is the report ready?")
	for _, both := range []bool{false, true} {
		t.Run(fmt.Sprintf("both apps %v", both), func(t *testing.T) {
			in := []string{plantedOllie}
			if both {
				in = append(in, plantedSwitchboard)
			}
			s := newSeatRoom(t, map[string][]string{testChannelID: in})
			for i := 0; i < cap(s.gw.cfg.dispatchSem); i++ {
				s.gw.cfg.dispatchSem <- struct{}{} // acknowledged, not delivered
			}
			s.ollie(line)
			if got := s.got(); len(got) != 0 {
				t.Fatalf("delivered before the restart: %v", got)
			}
			s.restart()
			if both {
				s.switchboard(line)
			}
			for i := 0; i < 2; i++ {
				if err := s.gw.recoverPending(); err != nil {
					t.Fatal(err)
				}
				s.wait()
			}
			s.ollie(line)
			if body := s.wantOnly("ollie-main", 1); !strings.Contains(body, "thread="+seatRoomRoot) {
				t.Errorf("the reminder lost its thread:\n%s", body)
			}
		})
	}
}

// The seat's session is replaced while its line is on the way: gc no longer
// knows the bound one. The line waits and goes to the session bound now.
func TestSeatRoomLineFollowsAChangedSession(t *testing.T) {
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedOllie}})
	s.gc.respStatus = func(n int) int {
		s.gc.mu.Lock()
		defer s.gc.mu.Unlock()
		if strings.Contains(s.gc.calls[n].path, "/session/ollie-main") {
			return http.StatusNotFound
		}
		return 0
	}
	s.ollie(roomLine(testChannelID, "1700000000.005050", "", "is the report ready?"))
	s.wait()
	bf := baseBindingsFile()
	for i := range bf.Bindings {
		if bf.Bindings[i].Session == "ollie-main" {
			bf.Bindings[i].Session = "ollie-next"
		}
	}
	if err := os.WriteFile(s.bindPath, marshalBindings(t, bf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.bindStore.Load(s.bindPath, s.dirStore.Snapshot()); err != nil {
		t.Fatal(err)
	}
	r, err := s.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: "1700000000.005050"})
	if err != nil || r == nil {
		t.Fatalf("receipt: %v, %v", r, err)
	}
	if isTerminalStatus(r.Status) {
		t.Fatalf("the line ended as %s (%s) while its session was gone", r.Status, r.Reason)
	}
	for i := 0; i < 3; i++ {
		s.gw.triggerDelivery(r.Origin)
		s.wait()
	}
	if n := len(s.got()["ollie-next"]); n != 1 {
		t.Fatalf("deliveries to the session bound now = %d, want 1 (all: %v)", n, s.got())
	}
}

// ---- who writes, and who hears ------------------------------------------------

func TestSeatRoomOwnPostsDoNotComeBack(t *testing.T) {
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedOllie}})
	for i, thread := range []string{"", seatRoomRoot} {
		post := roomLine(testChannelID, fmt.Sprintf("1700000000.00506%d", i), thread, "<@U0HUMAN01> here is the report")
		post["user"], post["bot_id"], post["app_id"] = "U0AAAAAA1", "B0AAAAAA1", ollieAppID
		s.ollie(post)
	}
	if got := s.got(); len(got) != 0 {
		t.Fatalf("the seat's own posts woke %v", got)
	}
}

// Two seats' apps in one room: the row still says who wakes, and each line wakes
// that seat once.
func TestSeatRoomTwoSeatAppsKeepToTheRow(t *testing.T) {
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedOllie}})
	for i, tc := range []struct{ text, want string }{{"hello team", "ollie-main"}, {"<@U0AAAAAA2> hello", "riley-main"}} {
		line := roomLine(testChannelID, fmt.Sprintf("1700000000.00507%d", i), "", tc.text)
		s.ollie(line)
		s.seat(rileyAppID, "riley-secret", "U0AAAAAA2", line)
		if got := s.got(); len(got[tc.want]) != 1 || len(got) != i+1 {
			t.Fatalf("%q: deliveries %v, want one to %s", tc.text, got, tc.want)
		}
	}
}

// ---- the marks a person sees ---------------------------------------------------

// The marks come from the app that can place them: the switchboard's wherever it
// can read the room, the seat's own where it cannot.
func TestSeatRoomMarksComeFromAnAppInTheRoom(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []string
		want string
	}{
		{"only the seat's app", []string{plantedOllie}, plantedOllie},
		{"both apps", []string{plantedSwitchboard, plantedOllie}, plantedSwitchboard},
	} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, delivery fails %v", tc.name, fails), func(t *testing.T) {
				s := newSeatRoom(t, map[string][]string{testChannelID: tc.in})
				s.gw.visibleAcks = true
				if fails {
					s.gc.respStatus = func(int) int { return http.StatusBadRequest }
				}
				line := roomLine(testChannelID, "1700000000.005080", "", "is the report ready?")
				s.ollie(line)
				if len(tc.in) > 1 {
					s.switchboard(line)
				}
				s.wait()
				for _, method := range []string{"reactions.add", "chat.postMessage"} {
					got := slices.Compact(s.slack.tokensOf(method, testChannelID))
					want := []string{tc.want}
					if method == "chat.postMessage" && !fails {
						want = nil
					}
					if !slices.Equal(got, want) {
						t.Errorf("%s was called with %v, want %v", method, got, want)
					}
				}
			})
		}
	}
}

// ---- no token's text anywhere ----------------------------------------------------

func TestSeatRoomWritesNoTokenAnywhere(t *testing.T) {
	var logged bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)
	for _, in := range [][]string{{plantedOllie}, {plantedSwitchboard, plantedOllie}, nil} {
		s := newSeatRoom(t, map[string][]string{testChannelID: in, "C0SEATOPEN": in})
		s.gw.visibleAcks = true
		for i, status := range []int{0, http.StatusBadRequest} {
			s.gc.respStatus = func(int) int { return status }
			for _, channel := range []string{testChannelID, "C0SEATOPEN"} {
				line := roomLine(channel, fmt.Sprintf("1700000000.00509%d", i), seatRoomRoot, "is the report ready?")
				s.ollie(line)
				if len(in) == 2 && channel == testChannelID {
					s.switchboard(line)
				}
				s.wait()
			}
		}
		s.gw.sweepOnce()
		s.wait()
		written := filesUnder(t, filepath.Dir(s.ingressDir))
		if len(written) < 6 {
			t.Fatalf("only %d files looked at: the search is empty", len(written))
		}
		written["the status"] = s.gw.healthzDetail()
		written["the posts in Slack"] = strings.Join(s.slack.posts, "\n")
		s.gc.mu.Lock()
		for _, c := range s.gc.calls {
			written["to gc"] += c.path + "\n" + c.idemKey + "\n" + c.body + "\n"
		}
		s.gc.mu.Unlock()
		for where, text := range written {
			if strings.Contains(text, "xoxb-planted") {
				t.Errorf("a token's text stands in %s", where)
			}
		}
	}
	log.SetOutput(before)
	if logged.Len() == 0 {
		t.Fatal("nothing was logged: the search is empty")
	}
	if strings.Contains(logged.String(), "xoxb-planted") {
		t.Error("a token's text stands in the log")
	}
}
