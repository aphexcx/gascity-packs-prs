package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Rooms without a mark.
//
// A room gets its mark (watermark) with the first line that comes in live, and
// the probe reads marked rooms only. So the first line ever written in a
// channel or a direct chat was lost for good when it was written while the
// adapter was down. After a start, and after the transport was down, the
// reader below asks Slack which rooms the bot is in and reads the ones without
// a mark from the last event the adapter took in. A room with something missed
// gets its mark and an unread stretch, and the probe replays that as it does
// any other: same filter, same handler, same hold and retry.
//
// Every event moves lastInboundAt, so a later line in a room without a mark
// never reached the adapter. The one exception is a line from before the bot
// was in the room: the read starts at the bot's own join line, when Slack
// shows one.

// Variables for the tests.
var (
	// livenessRoomEvery spaces the reader's history reads: 30 a minute, against
	// Slack's Tier 3 (50+ a minute for each method). The probe shares that: it
	// makes two more for each room in which something was missed.
	livenessRoomEvery = 2 * time.Second
	// livenessRoomRetryAfter: what Slack refused is asked for again so long
	// after, livenessRoomTries times in all.
	livenessRoomRetryAfter = time.Minute
)

const (
	livenessRoomTries = 4
	// livenessRoomBatch: after so many rooms, what was found is replayed, the
	// oldest line first.
	livenessRoomBatch = 10
)

// livenessRoomKinds are asked for one by one, so a missing scope leaves out
// its own kind only. Group direct chats (mpim) are not read: a replay takes
// the kind of a room from its id, which does not tell a group from a channel.
var livenessRoomKinds = []string{"im", "public_channel", "private_channel"}

type slackRoom struct {
	ID      string `json:"id"`
	Created int64  `json:"created"`
	kind    string // of livenessRoomKinds, by the list that has it
}

// channelTypeOfRoom is the channel_type that a live message of a listed room carries.
var channelTypeOfRoom = map[string]string{"im": "im", "public_channel": "channel", "private_channel": "group"}

// roomGap is a time without live delivery.
type roomGap struct {
	from string          // the ts of the last event before it; "" = not known, nothing is read
	done map[string]bool // rooms that had a mark when it ended (the probe's), or were read since
}

// openRoomGap notes the gap that ends now.
func (l *inboundLiveness) openRoomGap() roomGap {
	l.mu.Lock()
	defer l.mu.Unlock()
	gap := roomGap{done: make(map[string]bool, len(l.channels))}
	if !l.lastInboundAt.IsZero() {
		gap.from = slackTSFromTime(l.lastInboundAt)
	}
	for id := range l.channels {
		gap.done[id] = true
	}
	return gap
}

// noteTransportUp queues the gap that ends with this connection. Call it
// before the connection's first event is handled. With a gap queued already
// (on the first connection mostly the start's own) this one is dropped: the
// earlier one reaches further back, and is still to be read. Nil-safe.
func (l *inboundLiveness) noteTransportUp() {
	if l == nil {
		return
	}
	select {
	case l.roomGaps <- l.openRoomGap():
	default:
	}
}

// watchUnmarkedRooms reads every queued gap, the start's first, until ctx is
// done. What Slack refuses is asked for again.
func (l *inboundLiveness) watchUnmarkedRooms(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case gap := <-l.roomGaps:
			for try := 1; !l.readUnmarkedRooms(ctx, gap) && try < livenessRoomTries && livenessPause(ctx, livenessRoomRetryAfter); try++ {
			}
		}
	}
}

// readUnmarkedRooms lists the rooms, reads the unmarked ones, the newest
// first, and has the probe replay what was missed. Reports whether all was
// read that can be; called again with the same gap it reads what is left.
func (l *inboundLiveness) readUnmarkedRooms(ctx context.Context, gap roomGap) (all bool) {
	client, ok := l.fetch.(*slackHistoryClient)
	if !ok || gap.from == "" || l.cfg.backfillMaxWindow <= 0 || l.deliver == nil {
		return true
	}
	all = true
	refused := func(what string, err error) {
		all = all && strings.Contains(err.Error(), "missing_scope") // that will not be there a minute later
		if ctx.Err() == nil && !l.roomRefused[what] {               // said once
			l.roomRefused[what] = true
			log.Printf("inbound liveness: could not read %s: %s — a first line written there after %s is not known unless a later try reads it; rooms with a mark are read as ever", what, scrubSlackSecrets(err.Error()), slackTSClock(gap.from))
		}
	}
	bot, err := l.askBotUser(ctx, client)
	if errors.Is(err, errOtherWorkspace) {
		refused("any room without a mark", err)
		return true // the token stays the same
	}
	if err != nil {
		refused("the bot's own user, so the rooms without a mark", err)
		return all
	}
	var rooms []slackRoom
	for _, kind := range livenessRoomKinds {
		list, err := client.rooms(ctx, kind)
		if err != nil {
			refused("the list of "+kind+" rooms", err)
		}
		for _, r := range list {
			r.kind = kind
			rooms = append(rooms, r)
		}
	}
	rooms = slices.DeleteFunc(rooms, func(r slackRoom) bool { return gap.done[r.ID] })
	slices.SortStableFunc(rooms, func(a, b slackRoom) int { return cmp.Compare(b.Created, a.Created) })
	var found []string
	for i, room := range rooms {
		missed, err := l.markRoom(ctx, gap.from, bot, room.ID, channelTypeOfRoom[room.kind])
		if err != nil {
			refused("room "+room.ID, err)
		}
		gap.done[room.ID] = err == nil
		if missed {
			found = append(found, room.ID)
		}
		if len(found) > 0 && ((i+1)%livenessRoomBatch == 0 || i+1 == len(rooms)) {
			for !l.probe(ctx, probeModeRetry, "rooms without a mark", found...) && livenessPause(ctx, livenessRoomEvery) {
			}
			l.mu.Lock()
			reconnected := len(l.reconnectMarks) > 0
			l.mu.Unlock()
			if reconnected { // during that probe, which read no room with a mark
				l.probe(ctx, probeModeReconnect, "socket reconnect during a replay")
			}
			l.saveState()
			found = nil
		}
		if !livenessPause(ctx, livenessRoomEvery) {
			break
		}
	}
	return all
}

// markRoom reads one room above from and reports whether something was missed
// in it. If so the room has a mark afterwards, and the missed lines are owed to
// the probe as an unread stretch. A room that got its mark from a live line in
// the meantime keeps it. With the watched set full the room comes on top of it.
// The mark has the room's kind by Slack's list: a line that names a seat waits
// until somebody knows it (groupOf).
func (l *inboundLiveness) markRoom(ctx context.Context, from, bot, room, kind string) (bool, error) {
	now := l.now()
	if floor := slackTSFromTime(now.Add(-l.cfg.backfillMaxWindow)); compareSlackTS(from, floor) < 0 {
		from = floor
	}
	var msgs []slackHistoryMessage // oldest first
	for latest := ""; ; livenessPause(ctx, livenessRoomEvery) {
		page, more, err := l.fetchHistoryPage(ctx, room, from, latest, livenessHistoryLimit-len(msgs))
		if err != nil {
			return false, err
		}
		msgs = append(page, msgs...)
		if !more {
			break
		}
		if len(page) == 0 || len(msgs) >= livenessHistoryLimit {
			log.Printf("inbound liveness: channel=%s has no mark and more than %d messages since %s — the older ones are NOT read", room, len(msgs), slackTSClock(from))
			break
		}
		latest = page[0].TS // a short page with more to come: go on below it
	}
	first, last := "", ""
	for _, m := range msgs {
		if (m.Subtype == "channel_join" || m.Subtype == "group_join") && m.User == bot {
			first, last = "", "" // the lines so far were written before the bot was here
		}
		// A thread may hold a missed reply, whoever began it.
		if m.ReplyCount == 0 && (!historyMessageDispatchable(m) || l.originSource(room, m.TS) != inboundOriginUnknown) {
			continue
		}
		if first == "" {
			first = m.TS
		}
		last = m.TS
	}
	if first == "" {
		return false, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.channels[room] == nil {
		l.channels[room] = &livenessChannel{TeamID: l.teamID, WatermarkTS: last, LastSeenAt: now, Extra: len(l.channels) >= livenessMaxChannels}
	}
	if ch := l.channels[room]; ch.Kind == "" {
		ch.Kind = kind
	}
	// From the first missed line, not from the gap's start: the window's floor
	// may stand there, and a floor inside a stretch is an alarm.
	l.addStretchLocked(room, slackTSBefore(first), slackTSAfter(last), false)
	return true, nil
}

// learnBotUser returns the switchboard's bot user. After a start it is not
// known before the first live event, and without it a mention is replayed as an
// ordinary line: then Slack is asked (auth.test, which needs no scope).
func (l *inboundLiveness) learnBotUser(ctx context.Context) (string, error) {
	l.mu.Lock()
	bot := l.botUserID
	l.mu.Unlock()
	client, ok := l.fetch.(*slackHistoryClient)
	if bot != "" || !ok {
		return bot, nil
	}
	return l.askBotUser(ctx, client)
}

var errOtherWorkspace = errors.New("the bot token belongs to another workspace")

// askBotUser asks Slack for the token's bot user. A token of another workspace
// than the configured one tells nothing about this one: errOtherWorkspace.
func (l *inboundLiveness) askBotUser(ctx context.Context, client *slackHistoryClient) (string, error) {
	self, err := (&installChecker{botToken: client.token, httpClient: client.client}).callAuthTest(ctx)
	if err != nil {
		return "", fmt.Errorf("auth.test: %w", err)
	}
	if self.TeamID != l.cfg.accountID {
		return "", fmt.Errorf("%w (%s, and SLACK_WORKSPACE_ID is %s)", errOtherWorkspace, clipTeamIDForLog(self.TeamID), clipTeamIDForLog(l.cfg.accountID))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.botUserID = self.UserID
	return self.UserID, nil
}

// livenessPause waits d and reports whether ctx still stands.
func livenessPause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// rooms lists the rooms of one kind the bot is in.
func (c *slackHistoryClient) rooms(ctx context.Context, kind string) (out []slackRoom, err error) {
	q := url.Values{"types": {kind}, "limit": {"200"}, "exclude_archived": {"true"}}
	for {
		page, err := c.ask(ctx, "/users.conversations", q)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Channels...)
		if page.Meta.NextCursor == "" {
			return out, nil
		}
		q.Set("cursor", page.Meta.NextCursor)
	}
}
