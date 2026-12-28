package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// company_seat_ears.go: does a seat's own app still hear the channels it sits
// in? Slack sends an app one copy of each line. In a directory room the
// switchboard's app hears too, so a person's line there says that a copy for each
// seat of the row is due. When those stay away the seat's app has gone deaf: its
// subscription, its rights or its address changed, or it left the room. One
// subscription serves all of an app's channels, so this speaks for the channels
// only the seat's app is in as well. Nothing is asked of Slack: the status reads
// what came in.

const (
	// seatEarGrace outlasts Slack's retries of a copy it could not hand over
	// (at once, after one minute, after five).
	seatEarGrace = 10 * time.Minute
	// seatEarDeafAfter is how many lines in a row have to be missed. One can be
	// lost on its way.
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
	// newest is the Slack ts of the newest line heard. Slack's ts is the time of
	// the line, whichever app is told of it, so an older line is not due.
	newest string
	due    []seatEarLine
}

type seatEarLine struct {
	ts string
	at time.Time
}

func (e *seatEars) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

// of returns the ear of an app. The caller holds e.mu.
func (e *seatEars) of(appID string) *seatEar {
	if e.byApp == nil {
		e.byApp = map[string]*seatEar{}
	}
	ear := e.byApp[appID]
	if ear == nil {
		ear = &seatEar{}
		e.byApp[appID] = ear
	}
	return ear
}

// heard notes a channel line that an app's own copy brought.
func (e *seatEars) heard(appID, ts string) {
	if _, _, ok := splitSlackTS(ts); !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ear := e.of(appID)
	ear.heardAt = e.clock()
	if ear.newest == "" || compareSlackTS(ts, ear.newest) > 0 {
		ear.newest = ts
	}
	ear.due = slices.DeleteFunc(ear.due, func(l seatEarLine) bool { return compareSlackTS(l.ts, ear.newest) <= 0 })
}

// expect notes a line that the switchboard heard where the app sits too.
func (e *seatEars) expect(appID, ts string) {
	if _, _, ok := splitSlackTS(ts); !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ear := e.of(appID)
	if (ear.newest != "" && compareSlackTS(ts, ear.newest) <= 0) || len(ear.due) >= seatEarKeep {
		return
	}
	ear.due = append(ear.due, seatEarLine{ts: ts, at: e.clock()})
}

// expectSeatCopies is told of the switchboard's first copy of a room line. Only a
// person's line counts, and none that the backfill read later.
func (g *companyGateway) expectSeatCopies(env slackEventEnvelope, ev slackMessageEvent, room *CompanyRoom) {
	if env.replayed || ev.User == "" || ev.BotID != "" || ev.Subtype == "bot_message" {
		return
	}
	dir, apps := g.dirStore.Snapshot(), g.agentAppsSnapshot()
	for _, name := range room.Members {
		agent, ok := dir.AgentByName(name)
		if !ok || !g.isSeatApp(slackEventEnvelope{APIAppID: agent.AppID}, apps) {
			continue
		}
		g.ears.expect(agent.AppID, ev.TS)
	}
}

// seatEarsHealthz is one /healthz line for each registered seat app that has
// heard a channel or should have. onDisk is the newest line of each app by the
// receipts, for what a restart forgot.
func (g *companyGateway) seatEarsHealthz(apps *AgentApps, onDisk map[string]time.Time) string {
	dir := g.dirStore.Snapshot()
	if dir == nil {
		return ""
	}
	agents := slices.SortedFunc(slices.Values(dir.Agents()), func(a, b CompanyAgent) int { return cmp.Compare(a.Name, b.Name) })
	e := &g.ears
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.clock()
	var out strings.Builder
	for _, agent := range agents {
		if !g.isSeatApp(slackEventEnvelope{APIAppID: agent.AppID}, apps) {
			continue
		}
		last, missed, since := onDisk[agent.AppID], 0, time.Time{}
		if ear := e.byApp[agent.AppID]; ear != nil {
			if ear.heardAt.After(last) {
				last = ear.heardAt
			}
			for _, l := range ear.due {
				if now.Sub(l.at) < seatEarGrace {
					continue
				}
				if missed++; missed == 1 {
					since = l.at
				}
			}
		}
		if last.IsZero() && missed == 0 {
			continue
		}
		state, lastText := "ok", "none"
		if !last.IsZero() {
			lastText = last.UTC().Format(time.RFC3339)
		}
		switch {
		case missed < seatEarDeafAfter:
		case last.IsZero():
			state = "never_heard"
		default:
			state = "deaf"
		}
		fmt.Fprintf(&out, "seat_app_ears=%s agent=%s last_room_line=%s missed=%d", state, agent.Name, lastText, missed)
		if missed > 0 {
			fmt.Fprintf(&out, " missed_since=%s", since.UTC().Format(time.RFC3339))
		}
		out.WriteString("\n")
	}
	return out.String()
}
