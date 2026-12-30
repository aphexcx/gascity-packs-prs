package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// What a note, a list or an older record says about a named seat, and in which order a seat
// reads its lines (gp-h9smd).

// ---- the note about a batch ----

// Two lines go into the room as one batch. The adapter notes that on the record of the one
// that names a seat, once gc has the batch, and the note alone lets the batch in the seat's
// transcript count as the delivery, in this run and in the next one.
func TestSeatOrder_ABatchCountsByItsNote(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("the adapter starts again %v", restart), func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			s.sawLive()
			s.rooms[seatRoom] = "planner"
			reg, err := newDeliveryPolicyRegistry(writeDeliveryPolicyFile(t, fmt.Sprintf(`{"channels": {%q: {"mode": "digest", "interval_minutes": 60}}}`, seatRoom)))
			if err != nil {
				t.Fatal(err)
			}
			c := newInboundCoalescer(time.Hour, reg)
			c.deliver = func(channel string, batch []pendingChannelInbound) error {
				return deliverCoalescedBatch(s.cfg, channel, batch)
			}
			s.cfg.coalescer = c
			s.start(t)
			first := s.tell(t, orangesLine)
			s.soon(t, "the copy is held", s.heldAs(t, first, "ci-1", "not_posted"))
			newest := s.tell(t, "and one more line")
			s.set(func(c *seatCity) { c.silent = restart })
			c.mu.Lock()
			batch, mu, ok := c.takeLocked(seatRoom)
			c.mu.Unlock()
			if !ok || len(batch) != 2 {
				t.Fatalf("the buffer has %d lines, want two", len(batch))
			}
			c.deliverBatch(seatRoom, batch, mu)
			if note := fmt.Sprintf(`"seat_batch":%q`, newest); !strings.Contains(strings.ReplaceAll(s.onDisk(t), `": "`, `":"`), note) {
				t.Errorf("the record does not say %s:\n%s", note, s.onDisk(t))
			}
			if restart {
				s.stopped(t)
				s.set(func(c *seatCity) { c.silent = false })
				s.again(t)
			}
			s.soon(t, "the seat has the line by the batch", s.isDelivered(t, first, "ci-1"))
			s.quiet(t)
			if to := s.posts(""); len(to) != 0 {
				t.Errorf("the line was in the batch, and went to %v besides", to)
			}
		})
	}
}

// ---- the notes about who got a room's copy ----

// gc's receipt names the readers of a room's copy. The adapter notes those that got it, by
// gc's id. One that gc could not reach stands in the receipt under a name, and has no note.
func TestSeatOrder_TheNotesOfARoomsReaders(t *testing.T) {
	gc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"delivery":{"receipt_id":"rcpt-1","status":"delivered","members":[`+
			`{"session_id":"ci-1","status":"delivered"},{"session_id":"ci-2","status":"pending"},{"session_id":"finch","status":"failed","error":"no such session"}]}}`)
	}))
	t.Cleanup(gc.Close)
	cfg := mentionOnlyTestConfig(t, gc.URL)
	began := time.Now()
	if _, err := postInboundWithReceipt(cfg, externalInboundMessage{ProviderMessageID: "1700000000.000200", ReplyToMessageID: "1700000000.000100", Text: orangesLine,
		Conversation: conversationRef{Provider: "slack", ConversationID: seatRoom, Kind: "room"}}); err != nil {
		t.Fatal(err)
	}
	notes := func(session string) (list []mentionOnlyDelivery) {
		t.Helper()
		w := httptest.NewRecorder()
		handleMentionOnlyDeliveries(cfg.mentionOnlyDeliveries)(w, httptest.NewRequest(http.MethodGet, "/mention-only/deliveries?session_id="+session, nil))
		var said struct {
			Items      []mentionOnlyDelivery `json:"items"`
			RoomCopies []mentionOnlyDelivery `json:"room_copies"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &said); err != nil || said.Items == nil || said.RoomCopies == nil {
			t.Fatalf("the answer is %s (%v)", w.Body, err)
		}
		if len(said.Items) != 0 {
			t.Errorf("a room's copy stands among the listeners' for %s: %+v", session, said.Items)
		}
		return said.RoomCopies
	}
	for _, id := range []string{"ci-1", "ci-2"} {
		list := notes(id)
		if len(list) != 1 {
			t.Fatalf("%s has the notes %+v, want one", id, list)
		}
		n := list[0]
		if n.ID != id || n.ChannelID != seatRoom || n.TS != "1700000000.000200" || n.ThreadTS != "1700000000.000100" || n.Reason != mentionOnlyReasonRoom {
			t.Errorf("the note of %s is %+v", id, n)
		}
		if n.SentAt.Before(began.Add(-time.Second)) || n.ReceivedAt.Before(n.SentAt) {
			t.Errorf("the note of %s says sent %s and received %s", id, n.SentAt, n.ReceivedAt)
		}
	}
	if list := notes("finch"); len(list) != 0 {
		t.Errorf("a reader that gc could not reach has the notes %+v", list)
	}
}

// A listener is registered by a name. The note about its copy has gc's id of the session that
// got it, from gc's own answer to that post.
func TestSeatOrder_AListenersNoteHasGCsID(t *testing.T) {
	for name, answer := range map[string]string{
		"a receipt":           `{"delivery":{"receipt_id":"rcpt-1","status":"delivered","members":[{"session_id":"ci-1","status":"delivered"}]}}`,
		"no word of who":      `{"delivery":{"receipt_id":"rcpt-1","status":"delivered"}}`,
		"more than one of it": `{"delivery":{"receipt_id":"rcpt-1","status":"delivered","members":[{"session_id":"ci-1","status":"delivered"},{"session_id":"ci-2","status":"delivered"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			gc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = io.WriteString(w, answer)
			}))
			t.Cleanup(gc.Close)
			cfg := mentionOnlyTestConfig(t, gc.URL)
			b := mentionOnlyBinding{SessionID: "planner"}
			in := externalInboundMessage{ProviderMessageID: "1700000000.000300", Text: orangesLine, Conversation: conversationRef{Provider: "slack", ConversationID: seatRoom, Kind: "room"}}
			cfg.mentionOnlyDeliveries.record(b, mentionOnlyDelivery{SessionID: "planner", ChannelID: seatRoom, TS: in.ProviderMessageID, Provisional: true})
			p := postMentionOnlyInjection(cfg, "planner", orangesLine, nil, in)
			cfg.mentionOnlyDeliveries.confirm(b, seatRoom, in.ProviderMessageID, p.gave)
			want := map[string]string{"a receipt": "ci-1"}[name]
			if d := cfg.mentionOnlyDeliveries.forSession("planner"); len(d) != 1 || d[0].ID != want || d[0].Provisional {
				t.Errorf("the note is %+v, want the id %q", d, want)
			}
		})
	}
}

// ---- a list of registrations that is not loaded ----

// A file that is there and cannot be read is not an empty one: the word can be the agent's
// whose session that list would say. A file that is not there is an empty one.
func TestSeatOrder_AnUnreadListIsNotAnEmptyOne(t *testing.T) {
	broken := func(t *testing.T) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "broken.json")
		if err := os.WriteFile(path, []byte(`{"schema_version": `), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	missing := func(t *testing.T) string { t.Helper(); return filepath.Join(t.TempDir(), "none.json") }
	type rows func(*testing.T) string
	for _, c := range []struct {
		name          string
		rooms, direct rows
		directory     rows
		session       string // of the agent's direct messages, "" for none
		unread        string
		to            []string
	}{
		{name: "both are there", session: "desk-dm", to: []string{"desk-dm"}},
		{name: "none is there", rooms: missing, direct: missing},
		{name: "the rooms' rows cannot be read", rooms: broken, unread: unreadBindings},
		{name: "they cannot be read, and the direct messages say it", rooms: broken, session: "desk-dm", to: []string{"desk-dm"}},
		{name: "the rows for direct messages cannot be read", direct: broken, unread: unreadDMBindings},
		{name: "the directory cannot be read", directory: broken, session: "desk-dm", unread: unreadDirectory},
		{name: "there is no directory", directory: missing, session: "desk-dm"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var dm []DMBinding
			if c.session != "" {
				dm = []DMBinding{{Agent: "desk", Session: c.session}}
			}
			s := newSeatRoomRun(t, nil, nil, dm, func(df *companyDirectoryFile, _ *companyBindingsFile) {
				df.Agents = append(df.Agents, CompanyAgent{Name: "desk", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
			})
			g := s.h.gw
			if c.rooms != nil {
				g.bindStore = &companyBindingsStore{}
				_ = g.bindStore.Load(c.rooms(t), g.dirStore.Snapshot())
			}
			if c.direct != nil {
				g.dmBindStore = &dmBindingsStore{}
				_ = g.dmBindStore.Load(c.direct(t), g.dirStore.Snapshot())
			}
			if c.directory != nil {
				g.dirStore = &companyDirectoryStore{}
				_ = g.dirStore.Load(c.directory(t))
			}
			cfg := g.cfg
			cfg.companyGateway, cfg.companySelfBotUserID = g, "U0MAINAPP"
			for _, text := range []string{"desk please check", "<@U0MAINAPP> please check"} { // nobody's name, whatever the lists say
				if found := readSeats(cfg, g, nil, slackMessageEvent{User: "U_PERSON", Text: text, Channel: seatRoom, TS: "1700000000.000400"}, true); len(found) != 0 {
					t.Errorf("%q has the words %+v", text, found)
				}
			}
			for text, mentions := range map[string]bool{"@desk please check": false, "<@U0AAAAAA3> please check": true} {
				var unread string
				var to []string
				for _, m := range readSeats(cfg, g, nil, slackMessageEvent{User: "U_PERSON", Text: text, Channel: seatRoom, TS: "1700000000.000400"}, mentions) {
					unread = m.unread
					for _, n := range m.refs {
						to = append(to, n.Record)
					}
				}
				if unread != c.unread || !slices.Equal(to, c.to) {
					t.Errorf("%q: unread %q and the sessions %v, want %q and %v", text, unread, to, c.unread, c.to)
				}
			}
			if c.rooms != nil && c.unread == unreadBindings {
				whole, err := os.ReadFile(s.h.bindPath)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(t.TempDir(), "whole.json")
				if err := os.WriteFile(path, whole, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := g.bindStore.StageReload(path, g.dirStore.Snapshot()); err != nil || g.bindStore.isUnread() {
					t.Errorf("the file is whole again (%v), and the list still counts as not loaded", err)
				}
			}
		})
	}
}

// What the listing calls a word leads the command back to it, and no command line takes it for
// an option.
func TestSeatOrder_ASelectorLeadsBackToItsWord(t *testing.T) {
	for _, w := range []SeatWord{{At: 0}, {At: 7, Words: 2}, {At: -1, Words: 1}, {At: -12, Words: 1}} {
		at, not, ok := parseSeatSelector(w.selector())
		if !ok || at != w.At || not != "" || strings.HasPrefix(w.selector(), "-") {
			t.Errorf("%+v is called %q, which leads to %d, %q, %v", w, w.selector(), at, not, ok)
		}
	}
	for _, s := range []string{"", "w", "-1", "m0", "x3", "w3:", "3", "w1234567", "m-1"} {
		if _, _, ok := parseSeatSelector(s); ok {
			t.Errorf("%q is taken for a word", s)
		}
	}
}

// ---- a record that an older adapter wrote ----

// olderRecord writes a line's record as the adapter before this one did.
func (s *seatLane) olderRecord(t *testing.T, ts, text string, tune func(r map[string]any)) {
	t.Helper()
	s.lines++
	s.hist.mu.Lock()
	s.hist.byChan[seatRoom] = append(s.hist.byChan[seatRoom], histMsg(ts, "U_PERSON", text))
	s.hist.mu.Unlock()
	r := &IngressReceipt{Origin: ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts}, Kind: receiptKindSeats, ThreadRootTS: ts,
		Status: ingressStatusNoDelivery, Reason: "the line names seats", ReceivedAt: s.clock.now().UTC()}
	if _, _, err := s.cfg.companyGateway.store().Admit(r); err != nil {
		t.Fatal(err)
	}
	olderRows(t, filepath.Join(s.dir, "receipts", r.ID+".json"), tune)
}

// olderRows changes a record on the disk behind the adapter's back.
func olderRows(t *testing.T, path string, tune func(r map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	for field := range r {
		if strings.HasPrefix(field, "seat_") {
			delete(r, field)
		}
	}
	tune(r)
	if raw, err = json.Marshal(r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// question is a row by which that adapter asked whose a name is.
func question(record, name string, word int, told bool) map[string]any {
	row := map[string]any{"names": []any{map[string]any{"record": record, "name": name, "handle": true, "word": word}}}
	if told {
		row["told"] = true
	}
	return row
}

// Its questions stand there by name. The name is not read: every word of the line is asked
// anew, from the text and the registrations of today.
func TestSeatOrder_AnOlderQuestionIsAskedFromNothing(t *testing.T) {
	for _, told := range []bool{false, true} {
		t.Run(fmt.Sprintf("somebody was told %v", told), func(t *testing.T) {
			s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-2"}) // it was ci-1's
			s.sawLive()
			ts := fmt.Sprintf("%d.000001", s.clock.now().Unix())
			s.stopped(t)
			s.olderRecord(t, ts, orangesLine, func(r map[string]any) { r["seat_rows"] = []any{question("ci-1", "ops", 2, told)} })
			s.silent = true
			slack := s.slackWithout()
			slack.hide(ts)
			s.again(t)
			s.pass(8 * time.Minute)
			if to := s.posts(""); len(to) != 0 {
				t.Errorf("before the line was read again it went to %v", to)
			}
			s.soon(t, "the line has its sign, and the record says that somebody was told", func() bool { return s.signs(ts) > 0 && strings.Contains(s.onDisk(t), "seat_warned") })
			slack.hide("")
			s.soon(t, "the word has its place, and no name", func() bool {
				raw := s.onDisk(t)
				return strings.Contains(raw, "seat_asked") && !strings.Contains(raw, "ops") && !strings.Contains(raw, "ci-1")
			})
			s.set(func(c *seatCity) { c.silent = false })
			s.soon(t, "nothing of the line is open", s.through(t, ts))
			s.quiet(t)
			if to := s.posts(oranges); !slices.Equal(to, []string{"ci-2"}) || s.signs(ts) != 0 {
				t.Errorf("posted to %v with %d signs, want ci-2, who has the handle now", to, s.signs(ts))
			}
			if n := s.told(); (n == 0) != told {
				t.Errorf("%d mails; an older adapter had told somebody: %v", n, told)
			}
		})
	}
}

// A copy that is owed to an id stays owed to it. The record has no fingerprint: the first read
// of the line writes it, and before that nothing goes out. A text that was edited since is
// another one.
func TestSeatOrder_AnOlderCopyWaitsForItsText(t *testing.T) {
	for name, c := range map[string]struct {
		edited bool
		to     []string
		done   []string
	}{
		"the same text": {false, []string{"ci-1"}, []string{"ci-1 delivered"}},
		"edited since":  {true, []string{"ci-2"}, []string{"ci-1 by_a_person", "ci-2 delivered"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-2", "finch": "ci-2"})
			s.sawLive()
			ts := fmt.Sprintf("%d.000001", s.clock.now().Unix())
			s.stopped(t)
			s.olderRecord(t, ts, orangesLine, func(r map[string]any) {
				row := question("ci-1", "ops", 2, false)
				row["session"], row["held"] = "ci-1", seatNotPosted
				r["seat_rows"] = []any{row}
			})
			if c.edited {
				s.edit(ts, "please ask @finch about the lemons")
			}
			slack := s.slackWithout()
			slack.hide(ts)
			s.again(t)
			s.pass(3 * time.Minute)
			if to := s.posts(""); len(to) != 0 {
				t.Errorf("before the line was read again it went to %v", to)
			}
			slack.hide("")
			s.soon(t, "nothing of the line is open", s.through(t, ts))
			s.quiet(t)
			if _, _, done := s.owes(t, ts); !slices.Equal(done, c.done) || !slices.Equal(s.posts(""), c.to) {
				t.Errorf("posted to %v, the record says %v; want %v and %v", s.posts(""), done, c.to, c.done)
			}
			if !strings.Contains(s.onDisk(t), "seat_text") {
				t.Errorf("the record has no fingerprint:\n%s", s.onDisk(t))
			}
		})
	}
}

// In a directory room the record has the text itself: nobody asks Slack for it.
func TestSeatOrder_AnOlderQuestionInADirectoryRoom(t *testing.T) {
	const ts = "1700000000.009910"
	s := newSeatRoomRun(t, map[string]citySession{"ci-dm": {alias: "desk-dm", name: "desk-dm-main", lasting: "desk-dm"}, "ci-old": {alias: "old", name: "old-main", lasting: "old"}}, nil,
		[]DMBinding{{Agent: "desk", Session: "desk-dm"}}, func(df *companyDirectoryFile, _ *companyBindingsFile) {
			df.Agents = append(df.Agents, CompanyAgent{Name: "desk", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
			df.Rooms[0].AmbientWake = nil
		})
	s.silent, s.h.gw.cfg.draining = true, &atomic.Bool{}
	s.say(t, ts, "@desk please check")
	if !inTime(func() bool { return s.receipt(t, ts).asksSeats() }) {
		t.Fatal("the word is not asked")
	}
	s.h.gw.cfg.draining.Store(true)
	s.h.wait()
	olderRows(t, filepath.Join(s.h.ingressDir, s.receipt(t, ts).ID+".json"), func(r map[string]any) { r["seat_rows"] = []any{question("ci-old", "desk", 0, false)} })
	s.set(func(c *seatCity) { c.silent = false })
	s.again(t, nil)
	if !inTime(func() bool { return !s.receipt(t, ts).owesSeats() }) {
		t.Fatalf("the record still says %+v", s.receipt(t, ts))
	}
	s.h.wait()
	if to := s.posts("please check"); !slices.Equal(to, []string{"ci-dm"}) {
		t.Errorf("posted to %v, want the session of the agent's direct messages today", to)
	}
}

// ---- the order ----

// A newer copy waits five minutes at most from when it was ready, and then never again.
func TestSeatOrder_AWaitEndsAfterFiveMinutes(t *testing.T) {
	g := &companyGateway{}
	began := time.Now()
	asked := 0
	older := func() bool { asked++; return true }
	for _, c := range []struct {
		after time.Duration
		waits bool
	}{{0, true}, {companyUnreadAge - time.Second, true}, {companyUnreadAge, false}, {companyUnreadAge + time.Hour, false}} {
		if waits := g.waitsFor("a line|ci-1", nil, began.Add(c.after), older); waits != c.waits {
			t.Errorf("after %s the newer copy waits %v, want %v", c.after, waits, c.waits)
		}
	}
	if asked != 2 {
		t.Errorf("the older lines were looked for %d times, want twice: after five minutes nobody has to ask", asked)
	}
	if g.waitsFor("another line|ci-1", nil, began, func() bool { return false }) {
		t.Error("nothing is older, and the copy waits")
	}
}

// The last run left three lines of one seat, each in another state. They go out in the order
// in which they were written, each once.
func TestSeatOrder_AStartKeepsTheOrderOfItsLines(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1", "desk": "ci-1"})
	s.sawLive()
	s.silent = true
	var lines []string
	for i, text := range []string{"please ask @ops about the first thing", "please ask @desk about the second thing", "please ask @ops about the third thing"} {
		if i == 1 { // this one is owed to the id when the adapter stops
			s.set(func(c *seatCity) { c.silent, c.roomsUnread = false, true })
			s.soon(t, "the first copy is held", s.heldAs(t, lines[0], "ci-1", "not_posted"))
		}
		if i == 2 {
			s.soon(t, "the second copy is held", s.heldAs(t, lines[1], "ci-1", "not_posted"))
			s.set(func(c *seatCity) { c.silent = true })
		}
		lines = append(lines, s.tell(t, text))
		s.clock.pass(2 * time.Second)
	}
	s.soon(t, "the third word is asked", s.asks(t, lines[2], 1))
	s.stopped(t)
	s.set(func(c *seatCity) { c.silent, c.roomsUnread = false, false })
	s.again(t)
	s.soon(t, "all are through", func() bool {
		return !slices.ContainsFunc(lines, func(ts string) bool { return !s.through(t, ts)() })
	})
	s.quiet(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	var read []string
	for _, p := range s.posted {
		for _, word := range []string{"first", "second", "third"} {
			if strings.Contains(p[1], word+" thing") {
				read = append(read, word)
			}
		}
	}
	if !slices.Equal(read, []string{"first", "second", "third"}) {
		t.Errorf("the seat read %v", read)
	}
}

// A listener of a directory room is registered by a name, and its session has an older copy to
// come that is owed to its id. The listener's line waits for that one, five minutes at most.
func TestSeatOrder_AListenersLineWaitsForAnOlderCopy(t *testing.T) {
	const older, newer = "1700000000.009920", "1700000000.009930"
	for _, mended := range []bool{true, false} {
		t.Run(fmt.Sprintf("the older copy can go out in time %v", mended), func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, map[string]string{"ci-planner": "Quill"}, nil, noAmbient)
			s.h.gw.cfg.deliveredIDs, s.h.gw.cfg.bindingCheck = newDeliveredIDs(), newBindingCheckCache()
			var ahead atomic.Int64
			mentionOnlyNow = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
			t.Cleanup(func() { mentionOnlyNow = time.Now })
			if err := s.h.gw.cfg.mentionOnly.Set(testChannelID, mentionOnlyBinding{SessionID: "planner", Handle: "lookout"}); err != nil {
				t.Fatal(err)
			}
			s.rooms[seatRoom], s.roomsUnread = "somebody-else", true
			cfg := s.h.gw.cfg
			cfg.companyGateway = s.h.gw
			env := inChannel(plainRoomEnvelope(t, "Ev-"+older, seatRoom, older, "", "please ask Quill about the first thing"), "channel")
			cfg.companyGateway.admitSeats(cfg, env)
			go processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, env, func() {})
			owed := func() []string {
				r, _ := s.h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: seatRoom, TS: older})
				if r == nil {
					return nil
				}
				var held []string
				for _, row := range r.SeatRows {
					if !row.went() {
						held = append(held, row.Session)
					}
				}
				return held
			}
			if !inTime(func() bool { return slices.Equal(owed(), []string{"ci-planner"}) }) {
				t.Fatal("the older copy is not held")
			}
			s.say(t, newer, "@lookout and now the second thing")
			if s.goesOut("second thing") {
				t.Fatalf("the newer line went to %v before the older one", s.posts("second thing"))
			}
			want := []string{"first", "second"}
			if mended {
				s.set(func(c *seatCity) { c.roomsUnread = false })
			} else {
				want = []string{"second", "first"}
				ahead.Store(int64(companyUnreadAge + time.Minute))
				if !inTime(func() bool { return len(s.posts("second thing")) == 1 }) {
					t.Fatal("after five minutes the newer line still waits")
				}
				if held := owed(); !slices.Equal(held, []string{"ci-planner"}) {
					t.Errorf("the older debt is %v, want it held with its own tries", held)
				}
				s.set(func(c *seatCity) { c.roomsUnread = false })
			}
			if !inTime(func() bool { return len(s.posts("first thing")) == 1 && len(s.posts("second thing")) == 1 }) {
				t.Fatalf("the lines went to %v and %v, want each once", s.posts("first thing"), s.posts("second thing"))
			}
			s.h.wait()
			s.mu.Lock()
			defer s.mu.Unlock()
			var read []string
			for _, p := range s.posted {
				for _, word := range []string{"first", "second"} {
					if strings.Contains(p[1], word+" thing") {
						read = append(read, word)
					}
				}
			}
			if !slices.Equal(read, want) {
				t.Errorf("the session read %v, want %v", read, want)
			}
		})
	}
}

// ---- a road of the last run ----

// The line went out by another road, the handle that it opens with or a listener of the room,
// before gc said whose the name is, and then the adapter starts again. No record says whom
// that road reached. The seat's own copy is looked for first: the seat has the line once, and
// when it has ended, the next one is told that it may have read it.
func TestSeatOrder_ARoadOfTheLastRunIsLookedFor(t *testing.T) {
	for name, line := range map[string]string{
		"the handle it opens with": "@ops we need to talk about the oranges",
		"a listener":               "<@" + testBotUserID + "> " + orangesLine,
	} {
		for _, ended := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the session has ended %v", name, ended), func(t *testing.T) {
				s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
				s.sawLive()
				if name == "a listener" {
					if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "planner"}); err != nil {
						t.Fatal(err)
					}
				}
				s.silent = true
				ts := s.tell(t, line)
				s.soon(t, "the other road has brought it", func() bool { return s.given("ci-1", oranges) == 1 })
				s.soon(t, "the word is asked", s.asks(t, ts, 1))
				s.stopped(t)
				s.set(func(c *seatCity) { c.silent = false })
				if ended {
					s.gc.mu.Lock()
					s.gc.transcript = "unreadable"
					s.gc.mu.Unlock()
					s.onAsk = func(string) { // gc names the session, and it ends before the copy goes out
						if len(s.record(t, ts).Rows) == 1 && s.record(t, ts).Rows[0].Session == "ci-1" {
							s.set(func(c *seatCity) { c.onAsk = nil; c.sessions["ci-3"] = planner()["ci-1"] })
							s.end("ci-1")
						}
					}
				}
				s.again(t)
				if !ended {
					s.soon(t, "nothing of the line is open", s.through(t, ts))
					s.quiet(t)
					if n := s.given("ci-1", oranges); n != 1 || len(s.posts(oranges)) != 1 {
						t.Errorf("the seat was given the line %d times, by the posts %v", n, s.posts(oranges))
					}
					return
				}
				s.soon(t, "the next session has the debt", s.heldAs(t, ts, "ci-3", "not_posted"))
				s.gc.mu.Lock()
				s.gc.transcript = ""
				s.gc.mu.Unlock()
				s.soon(t, "nothing of the line is open", s.through(t, ts))
				s.mu.Lock()
				defer s.mu.Unlock()
				if last := s.posted[len(s.posted)-1]; last[0] != "ci-3" || !strings.Contains(last[1], lateLineTwice) {
					t.Errorf("the next session is not told that the one before may have read the line: %q", last)
				}
			})
		}
	}
}
