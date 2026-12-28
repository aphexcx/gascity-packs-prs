package main

import (
	"cmp"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

// company_seat_ears.go: does a seat's own app still hear the rooms it sits in?
// Slack sends an app one copy of each line. In a directory room the switchboard's
// app hears too, so a person's line there says that a copy for each seat of the
// row is due. When those stay away in a room, the seat's app has gone deaf there:
// its subscription (public and private channels have one each), its rights or its
// address changed, or it is not in the room. Nothing is asked of Slack: the status
// reads what came in.

const (
	// seatEarGrace outlasts Slack's retries of a copy it could not hand over
	// (at once, after one minute, after five).
	seatEarGrace = 10 * time.Minute
	// seatEarDeafAfter is how many lines in a row have to be missed in a room. One
	// can be lost on its way.
	seatEarDeafAfter = 3
	// seatEarKeep bounds the missed lines on record. A longer row is as deaf.
	seatEarKeep = 500
)

type seatEars struct {
	mu    sync.Mutex
	byApp map[string]*seatEar
	now   func() time.Time // nil: time.Now
}

type seatEar struct {
	heardAt time.Time
	rooms   map[string]*seatEarRoom // by channel id
}

type seatEarRoom struct {
	name, team string
	// newest is the Slack ts of the newest line heard here. Slack's ts is the time
	// of the line, whichever app is told of it, so an older line is not due.
	newest string
	due    []seatEarLine
}

type seatEarLine struct {
	ts string
	at time.Time
}

func (l seatEarLine) heardBy(newest string) bool {
	return newest != "" && compareSlackTS(l.ts, newest) <= 0
}

func (e *seatEars) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

// at returns the ear of an app and its part for a channel. The caller holds e.mu.
func (e *seatEars) at(appID, channel string) (*seatEar, *seatEarRoom) {
	if e.byApp == nil {
		e.byApp = map[string]*seatEar{}
	}
	ear := e.byApp[appID]
	if ear == nil {
		ear = &seatEar{rooms: map[string]*seatEarRoom{}}
		e.byApp[appID] = ear
	}
	room := ear.rooms[channel]
	if room == nil {
		room = &seatEarRoom{}
		ear.rooms[channel] = room
	}
	return ear, room
}

// heard notes a channel line that an app's own copy brought.
func (e *seatEars) heard(appID, channel, ts string) {
	if _, _, ok := splitSlackTS(ts); !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ear, room := e.at(appID, channel)
	ear.heardAt = e.clock()
	if !(seatEarLine{ts: ts}).heardBy(room.newest) {
		room.newest = ts
	}
	room.due = slices.DeleteFunc(room.due, func(l seatEarLine) bool { return l.heardBy(room.newest) })
}

// expect notes a line that the switchboard heard in a room where the app sits too.
func (e *seatEars) expect(appID string, in *CompanyRoom, ts string) {
	if _, _, ok := splitSlackTS(ts); !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, room := e.at(appID, in.ChannelID)
	room.name, room.team = in.Name, in.TeamID
	line := seatEarLine{ts: ts, at: e.clock()}
	if !line.heardBy(room.newest) && len(room.due) < seatEarKeep {
		room.due = append(room.due, line)
	}
}

// expectSeatCopies is told of the switchboard's first copy of a room line. Only a
// person's line counts, and none that the backfill read later.
func (g *companyGateway) expectSeatCopies(env slackEventEnvelope, ev slackMessageEvent, room *CompanyRoom) {
	if env.replayed || ev.User == "" || ev.BotID != "" || ev.Subtype == "bot_message" {
		return
	}
	dir, apps := g.dirStore.Snapshot(), g.agentAppsSnapshot()
	for _, name := range room.Members {
		if agent, ok := dir.AgentByName(name); ok && g.isSeatApp(slackEventEnvelope{APIAppID: agent.AppID}, apps) {
			g.ears.expect(agent.AppID, room, ev.TS)
		}
	}
}

// missed counts the lines that are missing for good, in all rooms that list the
// agent today, and names the rooms where they are enough to say that the app is
// deaf there.
func (ear *seatEar) missed(dir *CompanyDirectory, agent string, now time.Time) (n int, since time.Time, deafIn []string) {
	for channel, room := range ear.rooms {
		if row, ok := dir.RoomByChannel(room.team, channel); !ok || !dir.IsMember(row, agent) {
			continue
		}
		here := 0
		for _, l := range room.due {
			if now.Sub(l.at) < seatEarGrace {
				continue
			}
			here++
			if since.IsZero() || l.at.Before(since) {
				since = l.at
			}
		}
		n += here
		if here >= seatEarDeafAfter {
			deafIn = append(deafIn, room.name)
		}
	}
	slices.Sort(deafIn)
	return n, since, deafIn
}

// seatEarState is what is known of one seat's app. It names the agent and the
// rooms, so it is for the log only.
type seatEarState struct {
	word, agent string
	last, since time.Time
	missed      int
	deafIn      []string
}

func (s seatEarState) String() string {
	last := "none"
	if !s.last.IsZero() {
		last = s.last.UTC().Format(time.RFC3339)
	}
	out := fmt.Sprintf("seat_app_ears=%s agent=%s last_room_line=%s missed=%d", s.word, s.agent, last, s.missed)
	if s.missed > 0 {
		out += " missed_since=" + s.since.UTC().Format(time.RFC3339)
	}
	if len(s.deafIn) > 0 {
		out += " rooms=" + strings.Join(s.deafIn, ",")
	}
	return out
}

// seatEarStates is the state of each registered seat app that has heard a channel
// or should have, by the agent's name. What a restart forgot comes from the last
// sweep of the receipts.
func (g *companyGateway) seatEarStates() []seatEarState {
	var onDisk map[string]time.Time
	if c := g.dmStatusCounts.Load(); c != nil {
		onDisk = c.HeardBy
	}
	dir, apps := g.dirStore.Snapshot(), g.agentApps.Snapshot()
	agents := slices.Clone(dir.Agents()) // the directory's own
	slices.SortFunc(agents, func(a, b CompanyAgent) int { return cmp.Compare(a.Name, b.Name) })
	e := &g.ears
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.clock()
	var states []seatEarState
	for _, agent := range agents {
		if !g.isSeatApp(slackEventEnvelope{APIAppID: agent.AppID}, apps) {
			continue
		}
		s := seatEarState{word: "ok", agent: agent.Name, last: onDisk[agent.AppID]}
		if ear := e.byApp[agent.AppID]; ear != nil {
			if ear.heardAt.After(s.last) {
				s.last = ear.heardAt
			}
			s.missed, s.since, s.deafIn = ear.missed(dir, agent.Name, now)
		}
		if s.last.IsZero() && s.missed == 0 {
			continue
		}
		if len(s.deafIn) > 0 {
			s.word = "deaf"
			if s.last.IsZero() {
				s.word = "never_heard"
			}
		}
		states = append(states, s)
	}
	return states
}

// seatEarsHealthz is the /healthz part: how many apps are in each state, and no
// name. Anybody can ask that page, and a room's name can be a customer's.
func (g *companyGateway) seatEarsHealthz() string {
	states := g.seatEarStates()
	if len(states) == 0 {
		return ""
	}
	n := map[string]int{}
	for _, s := range states {
		n[s.word]++
	}
	return fmt.Sprintf("seat_app_ears_ok=%d\nseat_app_ears_deaf=%d\nseat_app_ears_never_heard=%d\n", n["ok"], n["deaf"], n["never_heard"])
}

// logSeatEars writes the state of a seat's app to the log when it, or the rooms
// it is deaf in, are not what the last sweep found, when the app hears its first
// line, and once a day: the age of the last line is told by no change.
func (g *companyGateway) logSeatEars() {
	said, day := map[string]string{}, g.ears.clock().UTC().Format(time.DateOnly)
	for _, s := range g.seatEarStates() {
		said[s.agent] = fmt.Sprint(day, s.word, s.last.IsZero(), s.deafIn)
		if g.earsSaid[s.agent] != said[s.agent] {
			log.Printf("company: %s", s)
		}
	}
	g.earsSaid = said
}
