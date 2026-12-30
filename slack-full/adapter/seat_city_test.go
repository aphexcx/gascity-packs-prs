package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A made-up gc for the tests of the named seats. It answers as the installed gc
// answered when it was measured for this build (gp-e4bit):
//
//   - a post at a session's path is accepted at once, also for one that has ended,
//     and the event stream says later how it ended;
//   - a room's readers are listed by the names they were registered under;
//   - starting a seat by its name answers with the session's id;
//   - an ended seat's record has no alias and no session name any more, and keeps the
//     seat's lasting name under configured_named_identity. A worker's keeps its alias.
//
// Every name, room and session in these files is made up.

type citySession struct {
	alias, name string
	lasting     string // the configured seat's name; "" for a worker
	closed      bool
	archived    bool // retired: gc leaves the record open
}

func (s citySession) ended() bool { return s.closed || s.archived }

type seatCity struct {
	mu            sync.Mutex
	sessions      map[string]citySession
	rooms         map[string]string // channel to the agent that gc gives it to
	groups        map[string]string // channel to the names that take part in gc's group for it, by commas
	defaultSeat   string            // gets a room of nobody with the first line there
	silent        bool              // no answer about a session
	silentOn      map[string]bool   // no answer about these
	roomsUnread   bool              // no answer about who has a room
	noStart       bool              // no answer to a start
	reopens       string            // the closed session that the next start of its seat opens again
	refusesStarts bool              // no seat of that name is configured
	onRooms       func()            // runs before an answer about who has a room, without the lock
	noRecords     bool              // the stored records cannot be read, and the session endpoint answers
	pending       bool              // a post is answered with "pending"
	answers       string            // gc's answer to every post, which lands nowhere
	wakes         []string          // the paths and bodies of the starts
	next          int               // counts the sessions that a start made
	asked         []string          // whom the adapter asked about, in order
	onAsk         func(name string) // runs before an answer about a session, without the lock
	// deaf: the room's own copy lands nowhere. For a city whose base keeps transcripts.
	deaf    bool
	inbound []externalInboundMessage // the rooms' own copies
	posted  [][2]string              // the posts: the session as the path spells it, and the text
	paste   *pasteGC
	base    http.Handler
	url     string
}

func newSeatCity(t *testing.T, base http.Handler, sessions map[string]citySession) *seatCity {
	t.Helper()
	c := &seatCity{sessions: sessions, rooms: map[string]string{}, groups: map[string]string{}, silentOn: map[string]bool{}, base: base}
	if c.sessions == nil {
		c.sessions = map[string]citySession{}
	}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

func (c *seatCity) set(change func(*seatCity)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

// end closes a session as gc does: a seat's names go, a worker's stay.
func (c *seatCity) end(id string) {
	c.set(func(c *seatCity) {
		s := c.sessions[id]
		if s.closed = true; s.lasting != "" {
			s.alias, s.name = "", ""
		}
		c.sessions[id] = s
	})
}

// called finds the live session that has name, or the ended one by its id. The caller
// holds the lock.
func (c *seatCity) called(name string) (id string, ok bool) {
	if _, ok := c.sessions[name]; ok {
		return name, true
	}
	for id, s := range c.sessions {
		if !s.ended() && name != "" && (name == s.alias || name == s.name) {
			return id, true
		}
	}
	return "", false
}

// readers lists the names under which gc has a room's readers. The caller holds the lock.
func (c *seatCity) readers(room string) (names []string) {
	if c.rooms[room] != "" {
		names = append(names, c.rooms[room])
	}
	for _, n := range strings.Split(c.groups[room], ",") {
		if n != "" {
			names = append(names, n)
		}
	}
	return names
}

func (c *seatCity) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	last := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	answer := func(status int, body string, args ...any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, body, args...)
	}
	bead, session := strings.Contains(r.URL.Path, "/bead/"), strings.Contains(r.URL.Path, "/session/") && !strings.HasSuffix(r.URL.Path, "/transcript") && r.URL.Query().Get("peek") == ""
	if r.Method == http.MethodGet && (bead || session) {
		c.mu.Lock()
		onAsk := c.onAsk
		c.mu.Unlock()
		if onAsk != nil {
			onAsk(last)
		}
	}
	c.mu.Lock()
	if onRooms := c.onRooms; onRooms != nil && strings.HasSuffix(r.URL.Path, "/extmsg/bindings") {
		c.mu.Unlock()
		onRooms()
		c.mu.Lock()
	}
	defer c.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/extmsg/inbound"):
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Message externalInboundMessage `json:"message"`
		}
		_ = json.Unmarshal(raw, &in)
		room := in.Message.Conversation.ConversationID
		if len(c.readers(room)) == 0 && c.defaultSeat != "" {
			c.rooms[room] = c.defaultSeat
		}
		if c.inbound = append(c.inbound, in.Message); c.paste != nil {
			if !c.deaf {
				c.fanOut(room, in.Message)
			}
			answer(http.StatusAccepted, `{}`)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/wake"):
		raw, _ := io.ReadAll(r.Body)
		name := strings.TrimSuffix(r.URL.Path[strings.Index(r.URL.Path, "/session/")+len("/session/"):], "/wake")
		c.wakes = append(c.wakes, r.URL.Path+" "+string(raw))
		if c.noStart || c.silent {
			answer(http.StatusServiceUnavailable, `{}`)
			return
		}
		if id, ok := c.called(name); ok && !c.sessions[id].ended() {
			answer(http.StatusOK, `{"status":"ok","id":%q}`, id)
			return
		}
		if s := c.sessions[c.reopens]; s.closed && s.lasting == name {
			c.sessions[c.reopens] = citySession{alias: name, name: name + "-desk", lasting: name}
			answer(http.StatusOK, `{"status":"ok","id":%q}`, c.reopens)
			return
		}
		for _, s := range c.sessions {
			if s.lasting == name && !c.refusesStarts { // the seat is configured: it starts anew
				c.next++
				id := fmt.Sprintf("ci-started-%d", c.next)
				c.sessions[id] = citySession{alias: name, name: name, lasting: name}
				answer(http.StatusOK, `{"status":"ok","id":%q}`, id)
				return
			}
		}
		answer(http.StatusNotFound, `{"status":404,"detail":"not_found: session not found: %q"}`, name)
		return
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
		// An id's path never leads to another session, and a name's only to a live one.
		name := strings.TrimSuffix(r.URL.Path[strings.Index(r.URL.Path, "/session/")+len("/session/"):], "/messages")
		raw, _ := io.ReadAll(r.Body)
		var sent gcSessionMessageRequest
		_ = json.Unmarshal(raw, &sent)
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		c.posted = append(c.posted, [2]string{name, sent.Message})
		if c.paste != nil {
			id, ok := c.called(name)
			if !ok {
				answer(http.StatusNotFound, `{"status":404,"detail":"session %q not found and not a configured named session"}`, name)
				return
			}
			r.URL.Path = strings.Replace(r.URL.Path, "/session/"+name+"/", "/session/"+id+"/", 1)
			if c.answers != "" {
				answer(http.StatusOK, "%s", c.answers)
				return
			}
			if c.pending {
				answer(http.StatusOK, `{"delivery":{"receipt_id":"rcpt-1","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`, id)
				return
			}
		}
	case r.Method == http.MethodGet && c.paste != nil && (strings.HasSuffix(r.URL.Path, "/transcript") || r.URL.Query().Get("peek") != ""):
		// A transcript and a pane are asked for by a name too. They are the session's.
		if parts := strings.Split(r.URL.Path, "/"); len(parts) > 5 {
			if id, ok := c.called(parts[5]); ok {
				parts[5] = id
				r.URL.Path = strings.Join(parts, "/")
			}
		}
	case r.Method != http.MethodGet || strings.Contains(r.URL.Path, "/events/"):
	case strings.HasSuffix(r.URL.Path, "/extmsg/bindings"):
		room := r.URL.Query().Get("conversation_id")
		switch {
		case c.roomsUnread:
			answer(http.StatusServiceUnavailable, `{}`)
		case room == "" || c.rooms[room] == "":
			answer(http.StatusOK, `{"items":[],"total":0}`)
		default:
			answer(http.StatusOK, `{"items":[{"Status":"active","SessionID":"","AgentName":%q,"Conversation":{"provider":"slack","conversation_id":%q}}],"total":1}`, c.rooms[room], room)
		}
		return
	case strings.HasSuffix(r.URL.Path, "/beads"):
		if c.roomsUnread {
			answer(http.StatusServiceUnavailable, `{}`)
			return
		}
		items := []map[string]any{}
		if r.URL.Query().Get("label") == "gc:extmsg-membership" {
			for _, room := range slices.Concat(keysOf(c.rooms), keysOf(c.groups)) {
				for _, name := range c.readers(room) {
					items = append(items, map[string]any{"status": "open", "labels": []string{"gc:extmsg-membership"},
						"metadata": map[string]string{"provider": "slack", "conversation_id": room, "session_id": name}})
				}
			}
		}
		raw, _ := json.Marshal(map[string]any{"items": items, "total": len(items)})
		answer(http.StatusOK, "%s", raw)
		return
	case bead || session:
		c.asked = append(c.asked, last)
		if c.silent || c.silentOn[last] || (bead && c.noRecords) {
			answer(http.StatusServiceUnavailable, `{}`)
			return
		}
		id, ok := c.called(last)
		if !ok || (bead && id != last) {
			answer(http.StatusNotFound, `{}`)
			return
		}
		s, state := c.sessions[id], "active"
		if s.archived {
			state = "archived"
		}
		if bead {
			status := "open"
			if s.closed {
				status = "closed"
			}
			raw, _ := json.Marshal(map[string]any{"id": id, "issue_type": "session", "status": status, "metadata": map[string]string{
				"alias": s.alias, "session_name": s.name, "state": state, "configured_named_identity": s.lasting}})
			answer(http.StatusOK, "%s", raw)
			return
		}
		if s.closed {
			state = "closed"
		}
		name := s.name
		if name == "" {
			name = "s-" + id
		}
		answer(http.StatusOK, `{"id":%q,"state":%q,"alias":%q,"session_name":%q}`, id, state, s.alias, name)
		return
	}
	c.mu.Unlock()
	defer c.mu.Lock()
	c.base.ServeHTTP(w, r)
}

// knowsEverybody answers the adapter's question about a session like a gc that has a live
// session of every name it is asked for, whose id is that name. The older fakes know no
// sessions, and count no such question among their calls.
func knowsEverybody(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get("X-GC-Request") != "gc-slack-adapter-seat-resolve" || !strings.Contains(r.URL.Path, "/bead/") {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"id":%q,"issue_type":"session","status":"open","metadata":{}}`, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
	return true
}

func keysOf(m map[string]string) (keys []string) {
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// fanOut writes the room's own copy into its readers' transcripts, as gc's reminder.
func (c *seatCity) fanOut(room string, msg externalInboundMessage) {
	text := reminderOpen + extmsgEnvelopeShort.header("slack", room) + msg.Actor.ID + " (human): " + msg.Text +
		extmsgEnvelopeShort.footer(msg.ProviderMessageID, msg.ReplyToMessageID) + "\n\nReply: example\n" + reminderClose
	for _, name := range c.readers(room) {
		if id, ok := c.called(name); ok && !c.sessions[id].ended() {
			c.paste.mu.Lock()
			c.paste.entries[id] = append(c.paste.entries[id], pasteEntry{c.paste.now(), text})
			c.paste.mu.Unlock()
		}
	}
}

// rowView is what the tests read of a copy on the line's record. They go by the file,
// which is what a person and the next start read.
type rowView struct {
	Session string `json:"session"`
	Held    string `json:"held"`
	End     string `json:"end"`
	Why     string `json:"why"`
	Detail  string `json:"detail"`
	To      string `json:"to"`
	Names   []struct {
		Record string `json:"record"`
	} `json:"names"`
}

type recordView struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Generation int64      `json:"generation"`
	ReceivedAt time.Time  `json:"received_at"`
	Rows       []rowView  `json:"seat_rows"`
	Done       []rowView  `json:"seat_rows_done"`
	Asked      []SeatWord `json:"seat_asked"`
	Open       string     `json:"seat_open"`
}

// withAsked puts a row without a session for each word that is asked beside the copies.
func (v recordView) withAsked() recordView {
	for range v.Asked {
		v.Rows = append(v.Rows, rowView{Detail: v.Open})
	}
	return v
}

func (s *seatLane) records(t *testing.T) (all []recordView) {
	t.Helper()
	for i := range s.lines {
		files, _ := filepath.Glob(filepath.Join(s.dir, "receipts", "in-*.json"))
		if i < len(files) {
			var v recordView
			raw, _ := os.ReadFile(files[i])
			_ = json.Unmarshal(raw, &v)
			all = append(all, v.withAsked())
		}
	}
	return all
}

func (v recordView) done(end string) (rows []rowView) {
	for _, r := range v.Done {
		if r.End == end {
			rows = append(rows, r)
		}
	}
	return rows
}

// seatLane is an adapter in front of a seatCity whose sessions keep transcripts, on a
// virtual clock, for rooms that are no company room.
type seatLane struct {
	*seatCity
	gc      *pasteGC
	cfg     config
	clock   *handClock
	hist    *fakeHistory
	mails   *noticeSpy
	onStart func()          // runs before the next run reads the records
	of      *companyGateway // whose directory and rows the adapter has, nil for none
	dir     string
	lines   int
	// shedding: the queue is full, and an event is dropped once Slack has its answer.
	shedding bool
}

// handClock is the lanes' clock. It moves only when a test moves it, so that a test says
// how old a line is.
type handClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *handClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *handClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func (c *handClock) sleep(cfg config, d time.Duration) bool {
	stops := func() bool { return cfg.draining != nil && cfg.draining.Load() }
	for until := c.now().Add(d); c.now().Before(until); time.Sleep(time.Millisecond) {
		if stops() {
			return false
		}
	}
	return !stops()
}

func newHandClock(t *testing.T, at time.Time) *handClock {
	t.Helper()
	c := &handClock{at: at.UTC().Truncate(time.Second)}
	prevNow, prevSleep := mentionOnlyNow, mentionOnlySleep
	mentionOnlyNow, mentionOnlySleep = c.now, c.sleep
	t.Cleanup(func() { mentionOnlyNow, mentionOnlySleep = prevNow, prevSleep })
	return c
}

const seatRoom = "C_SEATROOM"

func newSeatLane(t *testing.T, sessions map[string]citySession, handles map[string]string) *seatLane {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	mentionOnlyFailures.mu.Lock()
	mentionOnlyFailures.m = make(map[string]map[string]bool)
	mentionOnlyFailures.mu.Unlock()
	gc := &pasteGC{failed: map[string]string{}, entries: map[string][]pasteEntry{}}
	s := &seatLane{gc: gc, seatCity: newSeatCity(t, http.HandlerFunc(gc.serve), sessions), clock: newHandClock(t, time.Now()), hist: newFakeHistory(), mails: &noticeSpy{}, dir: t.TempDir()}
	s.paste, gc.now, gc.start = gc, s.clock.now, s.clock.now()
	gc.refuse = func(_ int, session, _ string) string {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.sessions[session].closed {
			return "session is closed: " + session
		}
		return ""
	}
	s.rooms[seatRoom] = "somebody-else"
	s.cfg = mentionOnlyTestConfig(t, s.url)
	s.cfg.cityPath, s.cfg.mentionOnlyOrder = t.TempDir(), &mentionOnlyOrder{}
	s.cfg.bindingCheck, s.cfg.deliveredIDs, s.cfg.draining = newBindingCheckCache(), newDeliveredIDs(), &atomic.Bool{}
	s.cfg.handlePrefix, s.cfg.handleAliases = "@", newTestHandleAliasRegistry(t)
	for handle, session := range handles {
		if err := s.cfg.handleAliases.Set(handle, session); err != nil {
			t.Fatal(err)
		}
	}
	s.cfg.inboundLiveness = newTestLiveness(t, s.cfg, s.hist, &fakeClock{t: s.clock.now()})
	s.start(t)
	t.Cleanup(s.stop)
	return s
}

// start gives the adapter a gateway over the records on disk, as a start does.
func (s *seatLane) start(t *testing.T) {
	t.Helper()
	receipts, err := NewIngressReceiptStore(filepath.Join(s.dir, "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.companyGateway = nil
	cfg := s.cfg
	cfg.coalescer = nil // main makes the buffer after the gateway, and tells it (roomBuffer)
	g := newCompanyGateway(cfg, &companyDirectoryStore{}, &companyBindingsStore{}, receipts)
	g.roomBuffer = s.cfg.coalescer
	if s.of != nil {
		g.dirStore, g.bindStore, g.dmBindStore, g.agentApps = s.of.dirStore, s.of.bindStore, s.of.dmBindStore, s.of.agentApps
	}
	g.sendLateNotice, g.now = s.mails.send, s.clock.now
	g.seatPlaces.Store(true) // no test starts it before there is something to read
	s.cfg.companyGateway = g
}

// tell brings one line of a person.
func (s *seatLane) tell(t *testing.T, text string) (ts string) {
	t.Helper()
	s.lines++
	ts = fmt.Sprintf("%d.%06d", s.clock.now().Unix(), s.lines)
	s.hist.mu.Lock()
	s.hist.byChan[seatRoom] = append(s.hist.byChan[seatRoom], histMsg(ts, "U_PERSON", text))
	s.hist.mu.Unlock()
	s.bring(inChannel(plainRoomEnvelope(t, "Ev-"+ts, seatRoom, ts, "", text), "channel"))
	return ts
}

// bring hands an event to the adapter, as the handler does once Slack has its answer.
func (s *seatLane) bring(env slackEventEnvelope) {
	s.cfg.companyGateway.admitSeats(s.cfg, env)
	if s.shedding {
		return
	}
	processSlackEvent(s.cfg, s.cfg.handleAliases, nil, nil, nil, nil, env, func() {})
}

// inChannel says what kind of conversation a live message was written in, as Slack does.
func inChannel(env slackEventEnvelope, kind string) slackEventEnvelope {
	env.Event = []byte(strings.Replace(string(env.Event), "{", fmt.Sprintf(`{"channel_type":%q,`, kind), 1))
	return env
}

// record reads the line's record from the disk.
func (s *seatLane) record(t *testing.T, ts string) (v recordView) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(s.dir, "receipts", "in-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r struct {
			recordView
			Origin ReceiptOrigin `json:"origin"`
		}
		if json.Unmarshal(raw, &r) == nil && r.Origin.TS == ts {
			return r.withAsked()
		}
	}
	return v
}

// posts lists the sessions that text was posted to, in order, as the posts spell them.
func (c *seatCity) posts(text string) (to []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.posted {
		if strings.Contains(p[1], text) {
			to = append(to, p[0])
		}
	}
	return to
}

// quiet lets the clock go on until no lane has work left.
func (s *seatLane) quiet(t *testing.T) {
	t.Helper()
	idle := make(chan struct{})
	go func() { dispatchInflightWG.Wait(); close(idle) }()
	s.soon(t, "every lane is through", func() bool {
		select {
		case <-idle:
			return true
		default:
			return false
		}
	})
}

// copies brings one line, and gives the sessions that got a copy beside the room's own,
// and what became of each name of the line.
func (s *seatLane) copies(t *testing.T, text string) (to, rows []string) {
	t.Helper()
	ts := s.tell(t, text)
	s.quiet(t)
	to = s.posts("")
	slices.Sort(to)
	return to, s.record(t, ts).ends(t)
}

// ends says how each copy of a record ended, and each word that nobody got the line for.
func (v recordView) ends(t *testing.T) (rows []string) {
	t.Helper()
	if len(v.Rows) > 0 {
		t.Errorf("rows are still open: %+v", v.Rows)
	}
	for _, r := range v.Done {
		who := r.Session
		if who == "" {
			who = "word"
		}
		rows = append(rows, strings.TrimSpace(who+" "+strings.TrimPrefix(r.End+" "+r.Why, "set_aside ")))
	}
	slices.Sort(rows)
	return rows
}

// given counts the copies of text in a session's transcript.
func (s *seatLane) given(session, text string) (n int) {
	s.gc.mu.Lock()
	defer s.gc.mu.Unlock()
	for _, e := range s.gc.entries[session] {
		if strings.Contains(e.text, text) {
			n++
		}
	}
	return n
}

// onDisk is everything in the adapter's records.
func (s *seatLane) onDisk(t *testing.T) string {
	t.Helper()
	var all strings.Builder
	if err := filepath.WalkDir(filepath.Join(s.dir, "receipts"), func(path string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) { // a write that is going on: its new file has its name by now
			return nil
		}
		if err != nil || d.IsDir() || strings.HasSuffix(path, ".tmp") {
			return err
		}
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		all.Write(raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// soon waits for something the adapter does by itself, while the clock moves on by a few
// seconds at a time.
func (s *seatLane) soon(t *testing.T, what string, done func() bool) {
	t.Helper()
	s.soonIn(t, what, done, 2*time.Second)
}

func (s *seatLane) soonIn(t *testing.T, what string, done func() bool, step time.Duration) {
	t.Helper()
	patience := 20 * time.Second
	if testing.Short() {
		patience = 3 * time.Second
	}
	for deadline := time.Now().Add(patience); !done(); time.Sleep(4 * time.Millisecond) {
		if time.Now().After(deadline) {
			raw, _ := json.Marshal(s.records(t))
			t.Fatalf("did not happen: %s; the records: %s", what, raw)
		}
		s.clock.pass(step)
	}
}

// told counts the mails that wake their reader: one for each thing somebody is told.
func (s *seatLane) told() (n int) {
	for _, m := range s.mails.all() {
		if m.Wake {
			n++
		}
	}
	return n
}

// since is when the line came in, by its record.
func (s *seatLane) since(t *testing.T, ts string) time.Time {
	t.Helper()
	return s.record(t, ts).ReceivedAt
}

// pass lets d go by in steps in which the lanes can work.
func (s *seatLane) pass(d time.Duration) {
	for step := 30 * time.Second; d > 0; d -= step {
		s.clock.pass(min(step, d))
		time.Sleep(6 * time.Millisecond)
	}
}

func (s *seatLane) stop() {
	s.cfg.draining.Store(true)
	dispatchInflightWG.Wait()
	s.cfg.companyGateway.deliverWG.Wait()
}

// again starts another run of the adapter on the records of the last one.
func (s *seatLane) again(t *testing.T) {
	t.Helper()
	run := adapterRun
	adapterRun = fmt.Sprintf("a run after %s", run)
	s.cfg.draining = &atomic.Bool{}
	s.cfg.channelClaims, s.cfg.mentionOnlyOrder, s.cfg.deliveredIDs = newEventDedupCache(time.Minute), &mentionOnlyOrder{}, newDeliveredIDs()
	s.start(t)
	s.cfg.companyGateway.seatPlaces.Store(false) // startRecovery reads what the last run left
	if s.onStart != nil {
		s.onStart()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); adapterRun = run })
	s.cfg.companyGateway.startRecovery(ctx)
}

// signs counts the sessions for which the line has its sign.
func (s *seatLane) signs(ts string) int {
	mentionOnlyFailures.mu.Lock()
	defer mentionOnlyFailures.mu.Unlock()
	return len(mentionOnlyFailures.m[seatRoom+"|"+ts])
}
