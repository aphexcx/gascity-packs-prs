package main

import (
	"cmp"
	"fmt"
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

// seatEarsHealthz is one /healthz line for each registered seat app that has
// heard a channel or should have. onDisk is the newest line of each app by the
// receipts, for what a restart forgot.
func (g *companyGateway) seatEarsHealthz(apps *AgentApps, onDisk map[string]time.Time) string {
	dir := g.dirStore.Snapshot()
	agents := slices.Clone(dir.Agents()) // the directory's own
	slices.SortFunc(agents, func(a, b CompanyAgent) int { return cmp.Compare(a.Name, b.Name) })
	e := &g.ears
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.clock()
	var out strings.Builder
	for _, agent := range agents {
		if !g.isSeatApp(slackEventEnvelope{APIAppID: agent.AppID}, apps) {
			continue
		}
		last, missed, since, deafIn := onDisk[agent.AppID], 0, time.Time{}, []string(nil)
		if ear := e.byApp[agent.AppID]; ear != nil {
			if ear.heardAt.After(last) {
				last = ear.heardAt
			}
			missed, since, deafIn = ear.missed(dir, agent.Name, now)
		}
		if last.IsZero() && missed == 0 {
			continue
		}
		state, lastText := "ok", "none"
		if len(deafIn) > 0 {
			state = "deaf"
		}
		if !last.IsZero() {
			lastText = last.UTC().Format(time.RFC3339)
		} else if state == "deaf" {
			state = "never_heard"
		}
		fmt.Fprintf(&out, "seat_app_ears=%s agent=%s last_room_line=%s missed=%d", state, agent.Name, lastText, missed)
		if missed > 0 {
			fmt.Fprintf(&out, " missed_since=%s", since.UTC().Format(time.RFC3339))
		}
		if len(deafIn) > 0 {
			fmt.Fprintf(&out, " rooms=%s", strings.Join(deafIn, ","))
		}
		out.WriteString("\n")
	}
	return out.String()
}
