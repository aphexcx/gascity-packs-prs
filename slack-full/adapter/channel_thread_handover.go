package main

import (
	"cmp"
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
)

// channel_thread_handover.go is the hand-over of a thread in a channel that is no
// company room (company_thread_handover.go has the rest). No roster says who reads
// such a channel. So both sides are sessions, by their names in gc, and a session
// has to do with a thread when it posted there or is bound to the channel.

// channelSession is a live session as gc names it.
type channelSession struct {
	id, name    string
	identifiers []string
}

func (s *channelSession) is(session string) bool {
	return slices.ContainsFunc(s.identifiers, func(id string) bool { return canonicalSessionKey(id) == canonicalSessionKey(session) })
}

// threadSession returns the session called name if it can have the thread: gc has
// it, and it posted in the thread or is bound to the channel. Then it can answer
// there too. The error says what is missing.
func threadSession(cfg config, key threadParticipantKey, name string) (*channelSession, error) {
	answer := askGCSessionIdentity(cfg, name, seatSessionLookupTimeout)
	if answer.failed {
		return nil, errNotKnown{refuseHandOver(http.StatusConflict, "gc did not say whether it has a session %q, try again", name)}
	}
	rec := answer.rec
	s := &channelSession{id: rec.ID, name: cmp.Or(rec.Alias, rec.Name), identifiers: []string{rec.ID, rec.Alias, rec.Name}}
	s.identifiers = slices.DeleteFunc(s.identifiers, func(id string) bool { return id == "" })
	if !answer.found || s.name == "" || !s.is(name) { // gc clears the names of a session that ended
		return nil, refuseHandOver(http.StatusNotFound, "gc has no session %q", name)
	}
	posters, _ := cfg.ownThreads.posters(key.ChannelID, key.ThreadRootTS)
	bound := func(b mentionOnlyBinding) bool { return bindingMatchesAnyIdentifier(b, s.identifiers) }
	cfg.bindingCheck = nil // it remembers for a minute that a session is not bound
	if !slices.ContainsFunc(posters, s.is) && !slices.ContainsFunc(cfg.mentionOnly.ForChannel(key.ChannelID), bound) &&
		!sessionIsGCParticipantInRoom(cfg, s.identifiers, key.ChannelID) {
		return nil, refuseHandOver(http.StatusConflict, "%s neither posted in thread %s nor is bound to the channel", s.name, key.ThreadRootTS)
	}
	return s, nil
}

// threadSessionNamed is threadSession for a name that can also be an agent's: then
// it is the agent's session, as the bindings of the company directory say.
func (g *companyGateway) threadSessionNamed(key threadParticipantKey, name string) (*channelSession, error) {
	s, err := threadSession(g.cfg, key, name)
	if err == nil {
		return s, nil
	}
	var sessions []string
	add := func(session, city string) {
		if session != "" && !slices.Contains(sessions, session) && (city == "" || city == g.cfg.cityName) {
			sessions = append(sessions, session)
		}
	}
	if bd, ok := g.dmBindStore.Snapshot().BindingFor(name); ok {
		add(bd.Session, bd.City)
	}
	if rooms := g.bindStore.Snapshot(); rooms != nil {
		for _, bd := range rooms.byPair {
			if bd.Agent == name {
				add(bd.Session, bd.City)
			}
		}
	}
	slices.Sort(sessions)
	for _, session := range sessions {
		if s, err = threadSession(g.cfg, key, session); err == nil {
			return s, nil
		}
	}
	return nil, err
}

// slackThreadRoot returns the root of the thread that the message of ts is in. It
// asks Slack, because the adapter keeps no record of such a channel's messages.
func slackThreadRoot(cfg config, channel, ts string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), threadContextFetchTimeout)
	defer cancel()
	page, err := fetchThreadRepliesPage(ctx, cfg.slackBotToken, url.Values{"channel": {channel}, "ts": {ts}, "limit": {"1"}})
	if err == nil && len(page.Messages) == 0 {
		err = errors.New("no such message")
	}
	if err != nil {
		return "", refuseHandOver(http.StatusConflict, "Slack did not show message %s of channel %s: %v", ts, channel, err)
	}
	return cmp.Or(page.Messages[0].ThreadTS, page.Messages[0].TS), nil
}

// handOverChannelThread is handOverThread for a channel that is no company room.
func (g *companyGateway) handOverChannelThread(req threadHandOverRequest) (*threadHandOverAnswer, error) {
	if slackKindFromChannelType("", req.ChannelID) != "room" {
		return nil, refuseHandOver(http.StatusNotFound, "%q is no channel", req.ChannelID)
	}
	if req.City != "" && req.City != g.cfg.cityName {
		return nil, refuseHandOver(http.StatusForbidden, "session %q is in city %s, and this adapter serves city %s", req.Session, req.City, g.cfg.cityName)
	}
	root, err := slackThreadRoot(g.cfg, req.ChannelID, req.ThreadTS)
	if err != nil {
		return nil, err
	}
	key := threadParticipantKey{ChannelID: req.ChannelID, ThreadRootTS: root}
	leaving, err := threadSession(g.cfg, key, req.Session)
	if err != nil {
		return nil, err
	}
	to, err := g.threadSessionNamed(key, req.To)
	if err != nil {
		return nil, err
	}
	if to.is(leaving.id) {
		return nil, refuseHandOver(http.StatusConflict, "%s is the calling session", req.To)
	}

	g.handOverMu.Lock()
	defer g.handOverMu.Unlock()
	last, err := g.readThreadHandOver(key)
	if err != nil {
		return nil, err
	}
	answer := &threadHandOverAnswer{ChannelID: key.ChannelID, ThreadTS: root, From: leaving.name, To: req.To, ToSession: to.name}
	if last != nil && !leaving.is(last.To) {
		if to.is(last.To) && leaving.is(last.From) {
			return answer, nil // the same command again, after a lost answer
		}
		_, err := threadSession(g.cfg, key, last.To)
		if errors.As(err, new(errNotKnown)) {
			return nil, err
		}
		if err == nil {
			return nil, refuseHandOver(http.StatusConflict, "the thread is with %s, so %s has to hand it over", last.To, last.To)
		}
	}
	if err := g.recordHandOver(key, last, leaving.name, to.name); err != nil {
		return nil, err
	}
	return answer, nil
}

// channelLineTaker returns the session that has the thread of msg since a
// hand-over, when msg is an untagged line of a thread in a channel that is no
// company room. The line then goes to that session by the mention-only road, and
// the channel gets no copy, because gc wakes everybody bound to the channel with
// it. That costs gc's record of the line: gc cannot record a line without waking
// the channel.
//
// It answers nil when the thread was never handed over, and also when gc has no such
// session. The line then goes the way of every other one, the channel's copy
// included, because a line that one session too many hears is better than a line
// that nobody hears.
func (g *companyGateway) channelLineTaker(cfg config, env slackEventEnvelope, msg slackMessageEvent) *mentionOnlyTarget {
	line := CompanyMessage{TS: msg.TS, ThreadTS: msg.ThreadTS, Text: msg.Text, Blocks: msg.Blocks}
	if g == nil || slackKindFromChannelType(msg.ChannelType, msg.Channel) != "room" || !isCompanyThreadReply(line) ||
		msg.Type == "app_mention" || slackTextMentionsUser(msg.Text, env.botUserID()) || slackTextMentionsUser(msg.Text, cfg.companySelfBotUserID) ||
		len(companyMentionAgents(g.dirStore.Snapshot(), line)) > 0 {
		return nil
	}
	key := threadParticipantKey{ChannelID: msg.Channel, ThreadRootTS: msg.ThreadTS}
	last, err := g.readThreadHandOver(key)
	if last == nil && err == nil {
		return nil
	}
	var s *channelSession
	if err == nil {
		s, err = threadSession(cfg, key, last.To)
	}
	if err != nil {
		log.Printf("hand-over: line channel=%s thread=%s ts=%s goes the way it went before: %v", msg.Channel, msg.ThreadTS, msg.TS, err)
		return nil
	}
	binding := mentionOnlyBinding{SessionID: s.id, SessionName: s.name}
	for _, b := range cfg.mentionOnly.ForChannel(msg.Channel) {
		if bindingMatchesAnyIdentifier(b, s.identifiers) {
			binding = b
			break
		}
	}
	return &mentionOnlyTarget{binding: mergeBindingIdentifiers(binding, s.identifiers), reason: mentionOnlyReasonOwnThread, claimSessionID: s.id}
}
