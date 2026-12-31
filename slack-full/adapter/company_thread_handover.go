package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// company_thread_handover.go is the adapter side of `gc slack
// hand-over-thread`: a seat that leaves a thread of a company room names the
// seat that takes it, and from then on the thread's untagged lines wake that
// seat alone. Tags keep their own rule. channel_thread_handover.go has the threads
// of other channels, whose files are here too.
//
// One small file per handed-over thread is the whole state. The routing reads
// it for each untagged line of a thread, so a hand-over counts from the moment
// the command answers and outlives a restart. It has no end date: the next
// hand-over of the thread takes its place, and it stays in the file below that.

type handOver struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

// threadHandOver is one thread's file: the newest hand-over, by which the
// routing goes, and the earlier ones, the oldest first.
type threadHandOver struct {
	TeamID       string `json:"team_id"` // empty in a channel that is no company room
	ChannelID    string `json:"channel_id"`
	ThreadRootTS string `json:"thread_root_ts"`
	handOver
	Earlier []handOver `json:"earlier,omitempty"`
}

// threadHandOverPath names the thread's file by a digest, so that nothing a
// request or an event says ever becomes part of a path. The file says which
// thread it is.
func (g *companyGateway) threadHandOverPath(key threadParticipantKey) string {
	sum := sha256.Sum256([]byte(key.TeamID + "\x00" + key.ChannelID + "\x00" + key.ThreadRootTS))
	return filepath.Join(g.cfg.companyHandOversDir, hex.EncodeToString(sum[:])+".json")
}

// readThreadHandOver returns what the thread's file says, nil when it has none.
func (g *companyGateway) readThreadHandOver(key threadParticipantKey) (*threadHandOver, error) {
	if g.cfg.companyHandOversDir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(g.threadHandOverPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the thread's last hand-over: %w", err)
	}
	var h threadHandOver
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("decode %s: %w", g.threadHandOverPath(key), err)
	}
	return &h, nil
}

// lineAnswer is who has the thread of one line; taker is set once done is closed.
type lineAnswer struct {
	at    time.Time
	done  chan struct{}
	taker *CompanyAgent
}

// lineAnswerKept is how long an answer is kept in memory: as long as the
// mention-only road's claim on a line. A line routed later goes by its receipt.
const lineAnswerKept = 10 * time.Minute

// lineTaker returns the seat that has the thread of msg since a hand-over, when
// msg is a person's untagged line of a thread. It answers nil when the thread was
// never handed over, and also when that seat cannot get the line. The line then
// keeps its usual readers, because a line that one seat too many hears is better
// than a line that nobody hears.
//
// The delivery, the mention-only road and the arrival reaction all ask here. The
// first one finds the answer and the others get the same, so that no road keeps
// silent for a seat that another road did not wake.
func (g *companyGateway) lineTaker(dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, root string) *CompanyAgent {
	if !isCompanyThreadReply(msg) || len(companyMentionAgents(dir, msg)) > 0 {
		return nil
	}
	line := ReceiptOrigin{TeamID: msg.TeamID, ChannelID: msg.ChannelID, TS: msg.TS}
	now := g.now()
	g.lineAnswersMu.Lock()
	for other, a := range g.lineAnswers {
		if now.Sub(a.at) > lineAnswerKept {
			delete(g.lineAnswers, other)
		}
	}
	a, asked := g.lineAnswers[line]
	if !asked {
		a = &lineAnswer{at: now, done: make(chan struct{})}
		if g.lineAnswers == nil {
			g.lineAnswers = make(map[ReceiptOrigin]*lineAnswer)
		}
		g.lineAnswers[line] = a
	}
	g.lineAnswersMu.Unlock()
	if asked {
		<-a.done
		return a.taker
	}
	defer close(a.done)
	a.taker = g.findLineTaker(dir, room, msg, line, root)
	return a.taker
}

// findLineTaker finds lineTaker's answer and, for a handed-over thread, puts it
// on the line's receipt.
func (g *companyGateway) findLineTaker(dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, line ReceiptOrigin, root string) *CompanyAgent {
	last, err := g.readThreadHandOver(threadParticipantKey{TeamID: line.TeamID, ChannelID: line.ChannelID, ThreadRootTS: root})
	if err != nil {
		log.Printf("company: read hand-over channel=%s thread=%s: %v; the line keeps its usual readers", line.ChannelID, root, err)
		return nil
	}
	if last == nil {
		return nil
	}
	var receipt *IngressReceipt
	if store := g.storeOrNil(); store != nil {
		if receipt, err = store.Get(line); err != nil {
			log.Printf("company: read receipt channel=%s ts=%s: %v", line.ChannelID, line.TS, err)
		}
	}
	if receipt != nil && receipt.ThreadTaker != nil {
		taker, _ := dir.AgentByName(*receipt.ThreadTaker)
		return taker
	}
	name := ""
	taker, err := g.threadSeat(dir, room, last.To, func() (map[string]bool, bool) {
		ctx := context.Background()
		if g.othersWait(dir, room, msg, receipt) {
			// They get the line when this look is cut short. Without them the taker
			// is all that the line can wake, and a look cut short would end that.
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, companyChannelMembersMaxWait)
			defer cancel()
		}
		return g.freshChannelMembers(ctx, room.ChannelID)
	})
	if err != nil {
		log.Printf("company: line channel=%s thread=%s ts=%s keeps the thread's usual readers: %v", line.ChannelID, root, line.TS, err)
	} else {
		name = taker.Name
		if !dir.IsMember(room, name) {
			g.noteRosterDrift(room, taker)
		}
	}
	if receipt != nil {
		if err := g.commitReceipt(receipt, func(cur *IngressReceipt) { cur.ThreadTaker = &name }); err != nil {
			log.Printf("company: record who has the thread channel=%s ts=%s: %v", line.ChannelID, line.TS, err)
		}
	}
	return taker
}

// othersWait reports whether the line can wake somebody beside the seat that took
// its thread: a reader on the room's roster, or a mention-only session that is on
// record as having posted in the thread or that the line names. It goes by the
// line alone, so that it does not matter which road asks lineTaker first.
func (g *companyGateway) othersWait(dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, receipt *IngressReceipt) bool {
	usual := g.addThreadAmbientWakes(dir, room, receipt, msg, ComputeWakeSet(dir, msg, g.cfg.companySelfBotUserID))
	if len(usual.Wakes) > 0 {
		return true
	}
	in := mentionOnlyInput{
		bindings:      g.mentionOnlyOutsiders(slackMessageEvent{Channel: msg.ChannelID, User: msg.UserID}, room, false),
		botMentioned:  slackTextMentionsUser(msg.Text, g.cfg.companySelfBotUserID),
		isThreadReply: true,
		threadKnown:   true,
	}
	in.threadPosters, _ = g.cfg.ownThreads.posters(msg.ChannelID, msg.ThreadTS)
	in.target, _ = resolveAddressTarget(g.cfg, g.cfg.handleAliases, g.cfg.subteamAliases, msg.Text)
	if in.target != "" && g.cfg.handleAliases != nil {
		in.aliasedSessionID, _ = g.cfg.handleAliases.Get(in.target)
	}
	return len(selectMentionOnlyTargets(in)) > 0
}

// handOverWakes gives a person's untagged line in a handed-over thread to the
// seat that took the thread, in place of every other reader.
func (g *companyGateway) handOverWakes(dir *CompanyDirectory, room *CompanyRoom, current *IngressReceipt, msg CompanyMessage, decision RouteDecision) RouteDecision {
	if decision.Author != AuthorHuman {
		return decision
	}
	taker := g.lineTaker(dir, room, msg, receiptRootTS(current, msg))
	if taker == nil {
		return decision
	}
	decision.Wakes = []WakeTarget{{Agent: *taker, Kind: wakeKindThreadAmbient, Overlay: !dir.IsMember(room, taker.Name)}}
	decision.OverlayCandidates, decision.Reason = nil, ""
	return decision
}

// outsidersAfterHandOver reports whether ev is an untagged line of a handed-over
// thread, and returns which of bindings, the mention-only sessions outside the
// roster, can still get it, by a handle or a tag of the switchboard: all but the
// session of the seat that took the thread, which gets the line as that seat.
func (g *companyGateway) outsidersAfterHandOver(teamID string, ev slackMessageEvent, bindings []mentionOnlyBinding) (rest []mentionOnlyBinding, handedOver bool) {
	dir := g.dirStore.Snapshot()
	room, ok := dir.RoomByChannel(teamID, ev.Channel)
	if !ok {
		return bindings, false
	}
	msg := CompanyMessage{TeamID: teamID, ChannelID: ev.Channel, TS: ev.TS, ThreadTS: ev.ThreadTS, UserID: ev.User, Text: ev.Text, Blocks: ev.Blocks}
	taker := g.lineTaker(dir, room, msg, ev.ThreadTS)
	if taker == nil {
		return bindings, false
	}
	bound, ok := g.bindStore.Snapshot().BindingFor(room.Name, taker.Name)
	return slices.DeleteFunc(slices.Clone(bindings), func(b mentionOnlyBinding) bool {
		return ok && b.matchesSession(bound.Session)
	}), true
}

// handOverRefusal is a refused command: nothing was changed. Its status is a 4xx,
// always: the command reads a 5xx as an outcome that is not known.
type handOverRefusal struct {
	status int
	reason string
}

func (e *handOverRefusal) Error() string { return e.reason }

func refuseHandOver(status int, format string, args ...any) error {
	return &handOverRefusal{status: status, reason: fmt.Sprintf(format, args...)}
}

// errNotKnown is a refusal because Slack or gc did not answer: whether the seat or
// the session can have the thread is not known.
type errNotKnown struct{ error }

func (e errNotKnown) Unwrap() error { return e.error }

// threadHandOverRequest is the POST /internal/company/thread-handover body. The
// session is the caller's: the seat that leaves runs the command itself, and the
// adapter takes its word for who it is.
type threadHandOverRequest struct {
	Session   string `json:"session"`
	City      string `json:"city"`
	ChannelID string `json:"channel_id"`
	ThreadTS  string `json:"thread_ts"`
	To        string `json:"to"`
}

// threadHandOverAnswer says what the command did. From is a seat of Room, or a
// session in a channel that is no company room. There ToSession is the session that
// To names.
type threadHandOverAnswer struct {
	Room      string `json:"room,omitempty"`
	ChannelID string `json:"channel_id"`
	ThreadTS  string `json:"thread_ts"`
	From      string `json:"from"`
	To        string `json:"to"`
	ToSession string `json:"to_session,omitempty"`
}

func (g *companyGateway) handleThreadHandOver(w http.ResponseWriter, req *http.Request) {
	var body threadHandOverRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeAdminError(w, http.StatusBadRequest, "decode: "+err.Error())
		return
	}
	answer, err := g.handOverThread(body)
	var refusal *handOverRefusal
	switch {
	case errors.As(err, &refusal):
		writeAdminError(w, refusal.status, refusal.reason)
	case err != nil:
		writeAdminError(w, http.StatusInternalServerError, err.Error())
	default:
		writeAdminJSON(w, http.StatusOK, answer)
	}
}

func (g *companyGateway) handOverThread(req threadHandOverRequest) (*threadHandOverAnswer, error) {
	if _, _, ok := splitSlackTS(req.ThreadTS); !ok {
		return nil, refuseHandOver(http.StatusBadRequest, "%q is not a Slack timestamp", req.ThreadTS)
	}
	dir := g.dirStore.Snapshot()
	team, _ := dir.RoomTeam(req.ChannelID)
	room, ok := dir.RoomByChannel(team, req.ChannelID)
	if !ok {
		return g.handOverChannelThread(req)
	}
	key, receipts, err := g.threadOnRecord(team, req.ChannelID, req.ThreadTS)
	if err != nil {
		return nil, err
	}
	// One look at who is in the channel, for every seat the roster lacks. No line
	// waits for it, and cut short it would refuse the hand-over, so like the look
	// for a tagged agent it has no limit beyond the probe's own.
	members := sync.OnceValues(func() (map[string]bool, bool) { return g.freshChannelMembers(context.Background(), room.ChannelID) })
	leaving, err := g.seatsOfSession(dir, room, req.Session, req.City, members)
	if err != nil {
		return nil, err
	}
	if len(leaving) == 0 {
		return nil, refuseHandOver(http.StatusForbidden, "session %q holds no seat in room %s", req.Session, room.Name)
	}
	if slices.Contains(leaving, req.To) {
		return nil, refuseHandOver(http.StatusConflict, "%s is the calling session's own seat", req.To)
	}
	to, err := g.threadSeat(dir, room, req.To, members)
	if err != nil {
		return nil, err
	}

	g.handOverMu.Lock()
	defer g.handOverMu.Unlock()
	last, err := g.readThreadHandOver(key)
	if err != nil {
		return nil, err
	}
	answer := &threadHandOverAnswer{Room: room.Name, ChannelID: key.ChannelID, ThreadTS: key.ThreadRootTS, To: to.Name}
	switch {
	case last == nil:
		if len(receipts) == 0 {
			return nil, refuseHandOver(http.StatusNotFound, "no message of thread %s is on record here (messages are kept seven days), so nothing shows who holds it", key.ThreadRootTS)
		}
		holding := slices.IndexFunc(leaving, func(seat string) bool { return holdsThread(room, seat, receipts) })
		if holding < 0 {
			return nil, refuseHandOver(http.StatusForbidden, "nothing shows that %s holds thread %s: it neither posted nor was woken there, and it does not read the whole room", leaving[0], key.ThreadRootTS)
		}
		answer.From = leaving[holding]
	case slices.Contains(leaving, last.To):
		answer.From = last.To
	case last.To == to.Name && slices.Contains(leaving, last.From):
		answer.From = last.From
		return answer, nil // the same command again, after a lost answer
	default:
		// Only the seat that has the thread can leave it, as long as it can hear it.
		_, err := g.threadSeat(dir, room, last.To, members)
		if errors.As(err, new(errNotKnown)) {
			return nil, err
		}
		if err == nil {
			return nil, refuseHandOver(http.StatusConflict, "the thread is with %s, so %s has to hand it over", last.To, last.To)
		}
		answer.From = leaving[0]
	}
	if err := g.recordHandOver(key, last, answer.From, to.Name); err != nil {
		return nil, err
	}
	return answer, nil
}

// recordHandOver writes the thread's file: the new hand-over, and the ones before
// it from last. g.handOverMu is held.
func (g *companyGateway) recordHandOver(key threadParticipantKey, last *threadHandOver, from, to string) error {
	next := threadHandOver{TeamID: key.TeamID, ChannelID: key.ChannelID, ThreadRootTS: key.ThreadRootTS,
		handOver: handOver{From: from, To: to, At: g.now().UTC()}}
	if last != nil {
		next.Earlier = append(last.Earlier, last.handOver)
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := companyWriteFileAtomic(g.threadHandOverPath(key), data); err != nil {
		return fmt.Errorf("record the hand-over: %w", err)
	}
	log.Printf("company: thread handed over channel=%s thread=%s from=%s to=%s", key.ChannelID, key.ThreadRootTS, from, to)
	return nil
}

// threadOnRecord names the thread of ts, which can be any message of it, and
// returns what is on record of the thread.
func (g *companyGateway) threadOnRecord(team, channel, ts string) (threadParticipantKey, []*IngressReceipt, error) {
	key := threadParticipantKey{TeamID: team, ChannelID: channel, ThreadRootTS: ts}
	store := g.storeOrNil()
	if store == nil {
		return key, nil, refuseHandOver(http.StatusConflict, "the adapter cannot read its receipts, try again")
	}
	named, err := store.Get(ReceiptOrigin{TeamID: team, ChannelID: channel, TS: ts})
	if err != nil {
		return key, nil, fmt.Errorf("read receipt: %w", err)
	}
	if named != nil {
		body, _ := store.loadBody(named)
		key.ThreadRootTS = receiptRootTS(named, decodeCompanyMessage(named.Origin, body))
	}
	receipts, err := store.ThreadReceipts(team, channel, key.ThreadRootTS)
	if err != nil {
		return key, nil, fmt.Errorf("list receipts: %w", err)
	}
	if named != nil {
		receipts = append(receipts, named) // the list lacks one that names no root
	}
	return key, receipts, nil
}

// holdsThread reports whether seat hears the thread by its receipts or by the
// room: it posted there, was woken there, or reads the whole room. A wake counts
// before gc has reported its end, for the seat runs the command in that turn.
func holdsThread(room *CompanyRoom, seat string, receipts []*IngressReceipt) bool {
	return slices.Contains(room.AmbientWake, seat) || slices.ContainsFunc(receipts, func(r *IngressReceipt) bool {
		if r.ThreadParticipantAgent == seat {
			return true
		}
		for _, target := range r.Targets {
			if target.Agent == seat && target.Status != companyTargetFailed {
				return true
			}
		}
		return false
	})
}

// threadSeat returns the agent called name if it can have a thread of room: it is
// in the room, and a session of this city is bound to it for the room. Then it
// hears the thread, can answer there and can hand it on. The error says what is
// missing.
func (g *companyGateway) threadSeat(dir *CompanyDirectory, room *CompanyRoom, name string, members func() (map[string]bool, bool)) (*CompanyAgent, error) {
	agent, ok := dir.AgentByName(name)
	if !ok {
		return nil, refuseHandOver(http.StatusNotFound, "no agent %q in the company directory", name)
	}
	bound, ok := g.bindStore.Snapshot().BindingFor(room.Name, name)
	if !ok {
		return nil, refuseHandOver(http.StatusConflict, "no session is bound to %s for room %s, so it could not answer there: run gc slack bind-company-agent --room %s --agent %s --session <its session>, then reload the adapter", name, room.Name, room.Name, name)
	}
	if bound.City != "" && bound.City != g.cfg.cityName {
		return nil, refuseHandOver(http.StatusConflict, "the session of %s is in city %s: its command to hand the thread on would reach that city's adapter, not this one", name, bound.City)
	}
	in, err := g.seatInRoom(dir, room, agent, members)
	if err != nil {
		return nil, err
	}
	if !in {
		return nil, refuseHandOver(http.StatusConflict, "%s is not in room %s", name, room.Name)
	}
	return agent, nil
}

// seatInRoom reports whether agent is on the room's roster or, by Slack's member
// list, in its channel.
func (g *companyGateway) seatInRoom(dir *CompanyDirectory, room *CompanyRoom, agent *CompanyAgent, members func() (map[string]bool, bool)) (bool, error) {
	if dir.IsMember(room, agent.Name) {
		return true, nil
	}
	list, ok := members()
	if !ok {
		return false, errNotKnown{refuseHandOver(http.StatusConflict, "Slack did not say whether %s is in room %s, try again", agent.Name, room.Name)}
	}
	return list[agent.BotUserID], nil
}

// seatsOfSession names the seats that session holds in room, by the rule of
// ensureTargets: the room's binding, else, for an agent the roster lacks, its
// direct-message binding. It is one seat as a rule; nothing keeps one session from
// holding two.
func (g *companyGateway) seatsOfSession(dir *CompanyDirectory, room *CompanyRoom, session, city string, members func() (map[string]bool, bool)) ([]string, error) {
	inCity := func(name string) string {
		if name == "" {
			return g.cfg.cityName
		}
		return name
	}
	var seats []string
	for _, agent := range dir.Agents() {
		var bound, boundCity string
		if bd, ok := g.bindStore.Snapshot().BindingFor(room.Name, agent.Name); ok {
			bound, boundCity = bd.Session, bd.City
		} else if bd, ok := g.dmBindStore.Snapshot().BindingFor(agent.Name); ok && !dir.IsMember(room, agent.Name) {
			bound, boundCity = bd.Session, bd.City
		}
		if bound == "" || canonicalSessionKey(bound) != canonicalSessionKey(session) || inCity(boundCity) != inCity(city) {
			continue
		}
		in, err := g.seatInRoom(dir, room, &agent, members)
		if err != nil {
			return nil, err
		}
		if in {
			seats = append(seats, agent.Name)
		}
	}
	return seats, nil
}
