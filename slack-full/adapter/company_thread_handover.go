package main

import (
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
	"strings"
	"time"
)

// company_thread_handover.go is the adapter side of `gc slack
// hand-over-thread`: a seat that leaves a thread of a company room names the
// seat that takes it, and from then on the thread's untagged lines wake that
// seat alone. Tags keep their own rule.
//
// One small file per handed-over thread is the whole state. The routing reads
// it for each untagged line of a thread, so a hand-over counts from the moment
// the command answers and outlives a restart. It has no end date: only the next
// hand-over of the thread replaces it.

type threadHandOver struct {
	TeamID       string    `json:"team_id"`
	ChannelID    string    `json:"channel_id"`
	ThreadRootTS string    `json:"thread_root_ts"`
	From         string    `json:"from"`
	To           string    `json:"to"`
	At           time.Time `json:"at"`
}

// threadHandOverPath names the thread's file by a digest, so that nothing a
// request or an event says ever becomes part of a path. The file says which
// thread it is.
func (g *companyGateway) threadHandOverPath(key threadParticipantKey) string {
	sum := sha256.Sum256([]byte(key.TeamID + "\x00" + key.ChannelID + "\x00" + key.ThreadRootTS))
	return filepath.Join(g.cfg.companyHandOversDir, hex.EncodeToString(sum[:])+".json")
}

// readThreadHandOver returns the thread's last hand-over, nil when it has none.
func (g *companyGateway) readThreadHandOver(key threadParticipantKey) (*threadHandOver, error) {
	if g.cfg.companyHandOversDir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(g.threadHandOverPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var h threadHandOver
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("decode %s: %w", g.threadHandOverPath(key), err)
	}
	return &h, nil
}

// threadTaker returns the seat that has the thread since a hand-over, for a line
// that tags no seat. It answers nil when the thread was never
// handed over, and also when that seat cannot get the line: it left the room, or
// Slack does not say who is there. The line then keeps its usual readers, because
// a line that one seat too many hears is better than a line that nobody hears.
// members is Slack's member list of the channel, for a seat the roster lacks.
func (g *companyGateway) threadTaker(dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, root string, members func(string) (map[string]bool, bool)) *CompanyAgent {
	if !isCompanyThreadReply(msg) || len(companyMentionAgents(dir, msg)) > 0 {
		return nil
	}
	last, err := g.readThreadHandOver(threadParticipantKey{TeamID: msg.TeamID, ChannelID: msg.ChannelID, ThreadRootTS: root})
	if err != nil {
		log.Printf("company: read hand-over channel=%s thread=%s: %v; the line keeps its usual readers", msg.ChannelID, root, err)
		return nil
	}
	if last == nil {
		return nil
	}
	agent, ok := dir.AgentByName(last.To)
	if !ok {
		return nil
	}
	if !dir.IsMember(room, agent.Name) {
		if live, ok := members(room.ChannelID); !ok || !live[agent.BotUserID] {
			return nil
		}
	}
	return agent
}

// handOverWakes gives a person's untagged line in a handed-over thread to the
// seat that took the thread, in place of every other reader. A seat the roster
// lacks goes on as a candidate, like any such participant.
func (g *companyGateway) handOverWakes(dir *CompanyDirectory, room *CompanyRoom, current *IngressReceipt, msg CompanyMessage, decision RouteDecision, members func(string) (map[string]bool, bool)) RouteDecision {
	if decision.Author != AuthorHuman {
		return decision
	}
	taker := g.threadTaker(dir, room, msg, receiptRootTS(current, msg), members)
	if taker == nil {
		return decision
	}
	alone := []WakeTarget{{Agent: *taker, Kind: wakeKindThreadAmbient}}
	if dir.IsMember(room, taker.Name) {
		decision.Wakes, decision.OverlayCandidates, decision.Reason = alone, nil, ""
	} else {
		decision.Wakes, decision.OverlayCandidates, decision.Reason = nil, alone, wakeReasonNoAmbientMembers
	}
	return decision
}

// outsidersLeftThread reports whether ev is an untagged line of a handed-over
// thread. A mention-only session outside the room's membership that posted in
// the thread follows it by a rule of its own, which ends there as well.
func (g *companyGateway) outsidersLeftThread(teamID string, ev slackMessageEvent) bool {
	dir := g.dirStore.Snapshot()
	room, ok := dir.RoomByChannel(teamID, ev.Channel)
	if !ok {
		return false
	}
	msg := CompanyMessage{TeamID: teamID, ChannelID: ev.Channel, TS: ev.TS, ThreadTS: ev.ThreadTS, Text: ev.Text, Blocks: ev.Blocks}
	return g.threadTaker(dir, room, msg, ev.ThreadTS, g.liveChannelMembers) != nil
}

// handOverRefusal is a refused command: nothing was changed.
type handOverRefusal struct {
	status int
	reason string
}

func (e *handOverRefusal) Error() string { return e.reason }

func refuseHandOver(status int, format string, args ...any) error {
	return &handOverRefusal{status: status, reason: fmt.Sprintf(format, args...)}
}

// threadHandOverRequest is the POST /internal/company/thread-handover body. The
// session is the caller's: the seat that leaves runs the command itself.
type threadHandOverRequest struct {
	Session   string `json:"session"`
	City      string `json:"city"`
	ChannelID string `json:"channel_id"`
	ThreadTS  string `json:"thread_ts"`
	To        string `json:"to"`
}

// threadHandOverAnswer says what the command did. Seen is false when no message
// of the thread is on record here, as with a mistyped timestamp or a thread that
// was quiet for longer than receipts are kept.
type threadHandOverAnswer struct {
	Room      string `json:"room"`
	ChannelID string `json:"channel_id"`
	ThreadTS  string `json:"thread_ts"`
	From      string `json:"from"`
	To        string `json:"to"`
	Seen      bool   `json:"seen"`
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
	dir := g.dirStore.Snapshot()
	team, _ := dir.RoomTeam(req.ChannelID)
	room, ok := dir.RoomByChannel(team, req.ChannelID)
	if !ok {
		return nil, refuseHandOver(http.StatusNotFound, "%q is not a company room", req.ChannelID)
	}
	if _, _, ok := splitSlackTS(req.ThreadTS); !ok {
		return nil, refuseHandOver(http.StatusBadRequest, "%q is not a Slack timestamp", req.ThreadTS)
	}
	store := g.storeOrNil()
	if store == nil {
		return nil, refuseHandOver(http.StatusServiceUnavailable, "receipt store unavailable")
	}
	// Any message of the thread names it; its receipt knows the root.
	key := threadParticipantKey{TeamID: team, ChannelID: req.ChannelID, ThreadRootTS: req.ThreadTS}
	r, err := store.Get(ReceiptOrigin{TeamID: team, ChannelID: req.ChannelID, TS: req.ThreadTS})
	if err != nil {
		return nil, fmt.Errorf("read receipt: %w", err)
	}
	seen := r != nil
	if seen && r.ThreadRootTS != "" {
		key.ThreadRootTS = r.ThreadRootTS
	}
	if !seen {
		replies, err := store.ThreadReceipts(team, req.ChannelID, req.ThreadTS)
		if err != nil {
			return nil, fmt.Errorf("list receipts: %w", err)
		}
		seen = len(replies) > 0
	}

	leaving, err := g.seatsOfSession(dir, room, req.Session, req.City)
	if err != nil {
		return nil, err
	}
	if len(leaving) == 0 {
		return nil, refuseHandOver(http.StatusForbidden, "session %q holds no seat in room %s", req.Session, room.Name)
	}
	to, ok := dir.AgentByName(req.To)
	if !ok {
		return nil, refuseHandOver(http.StatusNotFound, "no agent %q in the company directory", req.To)
	}
	if slices.Contains(leaving, to.Name) {
		return nil, refuseHandOver(http.StatusConflict, "%s is the calling session's own seat", to.Name)
	}
	in, err := g.seatInRoom(dir, room, to)
	if err != nil {
		return nil, err
	}
	if !in {
		return nil, refuseHandOver(http.StatusConflict, "%s is not in room %s", to.Name, room.Name)
	}
	if _, _, ok := g.seatSession(dir, room, to.Name); !ok {
		return nil, refuseHandOver(http.StatusConflict, "no session is bound to %s in room %s, so nobody would hear the thread", to.Name, room.Name)
	}

	g.handOverMu.Lock()
	defer g.handOverMu.Unlock()
	last, err := g.readThreadHandOver(key)
	if err != nil {
		return nil, fmt.Errorf("read the thread's last hand-over: %w", err)
	}
	from := strings.Join(leaving, ", ")
	answer := func() *threadHandOverAnswer {
		return &threadHandOverAnswer{Room: room.Name, ChannelID: key.ChannelID, ThreadTS: key.ThreadRootTS, From: from, To: to.Name, Seen: seen}
	}
	if last != nil && !slices.Contains(leaving, last.To) {
		if last.To == to.Name && last.From == from {
			return answer(), nil // the same command again, after a lost answer
		}
		// Only the seat that has the thread can leave it, as long as it is there.
		if holder, ok := dir.AgentByName(last.To); ok {
			in, err := g.seatInRoom(dir, room, holder)
			if err != nil {
				return nil, err
			}
			if in {
				return nil, refuseHandOver(http.StatusConflict, "the thread is with %s, so %s has to hand it over", last.To, last.To)
			}
		}
	}
	if last != nil && slices.Contains(leaving, last.To) {
		from = last.To
	}
	data, err := json.MarshalIndent(threadHandOver{
		TeamID: key.TeamID, ChannelID: key.ChannelID, ThreadRootTS: key.ThreadRootTS,
		From: from, To: to.Name, At: g.now().UTC(),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := companyWriteFileAtomic(g.threadHandOverPath(key), data); err != nil {
		return nil, fmt.Errorf("record the hand-over: %w", err)
	}
	log.Printf("company: thread handed over room=%s channel=%s thread=%s from=%s to=%s", room.Name, key.ChannelID, key.ThreadRootTS, from, to.Name)
	return answer(), nil
}

// seatSession returns the session that a wake of agent in room goes to, by the
// rule of ensureTargets: the room's binding, else, for an agent the roster
// lacks, its direct-message binding.
func (g *companyGateway) seatSession(dir *CompanyDirectory, room *CompanyRoom, agent string) (session, city string, ok bool) {
	if bd, ok := g.bindStore.Snapshot().BindingFor(room.Name, agent); ok {
		return bd.Session, bd.City, true
	}
	if !dir.IsMember(room, agent) {
		if bd, ok := g.dmBindStore.Snapshot().BindingFor(agent); ok {
			return bd.Session, bd.City, true
		}
	}
	return "", "", false
}

// seatInRoom reports whether agent is on the room's roster or, by Slack's member
// list, in its channel. The error says that Slack gave no list.
func (g *companyGateway) seatInRoom(dir *CompanyDirectory, room *CompanyRoom, agent *CompanyAgent) (bool, error) {
	if dir.IsMember(room, agent.Name) {
		return true, nil
	}
	members, ok := g.liveChannelMembers(room.ChannelID)
	if !ok {
		return false, refuseHandOver(http.StatusServiceUnavailable, "Slack did not say whether %s is in room %s, try again", agent.Name, room.Name)
	}
	return members[agent.BotUserID], nil
}

// seatsOfSession names the seats that session holds in room. It is one seat as
// a rule; nothing keeps one session from holding two.
func (g *companyGateway) seatsOfSession(dir *CompanyDirectory, room *CompanyRoom, session, city string) ([]string, error) {
	inCity := func(name string) string {
		if name == "" {
			return g.cfg.cityName
		}
		return name
	}
	var seats []string
	for _, agent := range dir.Agents() {
		bound, boundCity, ok := g.seatSession(dir, room, agent.Name)
		if !ok || canonicalSessionKey(bound) != canonicalSessionKey(session) || inCity(boundCity) != inCity(city) {
			continue
		}
		in, err := g.seatInRoom(dir, room, &agent)
		if err != nil {
			return nil, err
		}
		if in {
			seats = append(seats, agent.Name)
		}
	}
	return seats, nil
}
