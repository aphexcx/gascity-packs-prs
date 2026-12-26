package inbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/neversilent"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/wire"

	api "google.golang.org/api/chat/v1"
)

// These tests hold the adapter to a POST that gc never answers. The message
// may be with the agent or not. It is settled by proof, or posted again under
// a line that says it may be a repeat, and it is never left to an operator.
//
// The seat is played by its log, as in queued_test.go, but gc gave no receipt,
// so nothing names a session: the log is that of the agent the room is bound to.

var (
	// taken is a POST gc took and delivered, and whose answer was lost.
	taken = fakegc.PostStep{Drop: true}
	// notTaken is a POST that ended before gc had claimed the message.
	notTaken = fakegc.PostStep{Drop: true, HTTPStatus: 500}
)

func lostSetup(t *testing.T, edit ...func(*Options)) *retryFixture {
	t.Helper()
	rf := retrySetup(t, edit...)
	rf.gc.Configure(func(s *fakegc.Server) {
		s.Now = rf.clock.Now
		s.SessionLogs = map[string][]json.RawMessage{seatName: {}}
		s.Seats = map[string]string{space: seatName, otherSpace: seatName}
	})
	return rf
}

// proven makes gc's process the one that took the last answered POST, by which
// the adapter may post a message once more at once.
func proven(t *testing.T, rf *retryFixture) {
	t.Helper()
	rf.gc.Configure(func(s *fakegc.Server) { s.Health = healthAnswer(`{"uptime_sec":3600}`) })
	handle(t, rf.fixture, otherEvent("sign"))
	rf.clock.Add(time.Minute)
}

func (rf *retryFixture) seatIsGiven(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		e := rf.entry(t, userTurn(reminder(id)))
		rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[seatName] = append(s.SessionLogs[seatName], e) })
	}
}

// pass moves the clock on as the service does, one recovery pass every five
// seconds. A pass may fail while gc is away; the message must outlive that.
func (rf *retryFixture) pass(d time.Duration) {
	for end := rf.clock.Now().Add(d); rf.clock.Now().Before(end); {
		rf.clock.Add(5 * time.Second)
		_ = rf.p.Poll(context.Background())
	}
}

// posts are the POSTs of one message that reached gc, in order.
func (rf *retryFixture) posts(id string) []wire.InboundMessage {
	var out []wire.InboundMessage
	for _, m := range rf.gc.Inbound() {
		if m.ProviderMessageID == id {
			out = append(out, m)
		}
	}
	return out
}

func marked(m wire.InboundMessage) bool {
	first, rest, _ := strings.Cut(m.Text, "\n")
	return strings.HasPrefix(first, "[possible repeat]") && strings.Contains(first, "may be a repeat") && !strings.Contains(rest, "[possible repeat]")
}

func (rf *retryFixture) wantDelivered(t *testing.T, id string, posts int) {
	t.Helper()
	c := rf.change(t, id)
	if c.Status != "committed" || c.Reason != "delivered" || len(rf.posts(id)) != posts {
		t.Fatalf("%s: %s %q after %d POSTs, want it delivered after %d", id, c.Status, c.Reason, len(rf.posts(id)), posts)
	}
}

// gc took the message, its answer was lost, and gc restarted, so it would
// paste a second copy. The seat's log shows the first: nothing is posted.
func TestLostAnswerIsSettledByTheSeatsLog(t *testing.T) {
	rf := lostSetup(t)
	step := taken
	step.After = func(*httptest.ResponseRecorder) { rf.gc.Restart(healthAnswer(`{"uptime_sec":1}`)) }
	postSteps(rf, step)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.seatIsGiven(t, messageName)
	rf.pass(10 * time.Minute)
	rf.wantDelivered(t, messageName, 1)
	if n := rf.l.Counters["turns:"+space]; n != 1 || len(rf.raises.list()) != 0 {
		t.Fatalf("turns=%d mails=%d", n, len(rf.raises.list()))
	}
}

// The same gc process answers a repeat of a message it has delivered with
// no_route and the message's target. That is its receipt for the first copy.
func TestLostAnswerIsSettledByGCsOwnReceipt(t *testing.T) {
	for _, at := range []string{"at once", "later"} {
		t.Run(at, func(t *testing.T) {
			rf := lostSetup(t)
			if at == "at once" {
				proven(t, rf)
			}
			postSteps(rf, taken)
			handle(t, rf.fixture, event("lost", "message.created", message()))
			rf.pass(5 * time.Minute)
			rf.wantDelivered(t, messageName, 2)
			if n := rf.gc.Fanouts(messageName); n != 1 || len(rf.raises.list()) != 0 {
				t.Fatalf("copies given to the agent: %d, mails: %d", n, len(rf.raises.list()))
			}
		})
	}
}

// A repeat that finds nobody bound to the room is not a delivery.
func TestARepeatWithNoRouteIsNotADelivery(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, notTaken)
	rf.script(wire.Delivery{Status: "no_route"})
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(time.Minute)
	if c := rf.change(t, messageName); c.Status != "committed" || c.Reason != "no_route" || rf.l.Counters["no_route:"+space] != 1 {
		t.Fatalf("%s %q, counted %d", c.Status, c.Reason, rf.l.Counters["no_route:"+space])
	}
}

// gc never took the message, and the seat's log does not show it: it goes
// again, soon, under the one line that says so.
func TestLostAnswerIsPostedAgainAndSaysSo(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, notTaken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(15 * time.Second)
	rf.wantDelivered(t, messageName, 2)
	got := rf.posts(messageName)
	if marked(got[0]) || !marked(got[1]) || !strings.Contains(got[1].Text, "2026-10-22T10:00:00Z") || !strings.HasSuffix(got[1].Text, got[0].Text) {
		t.Fatalf("first copy:\n%s\nsecond copy:\n%s", got[0].Text, got[1].Text)
	}
}

// While gc answers nothing, the message is tried again with waits that grow to
// a minute, one mail goes to the room's seat, and it lands when gc is back.
func TestAnUnansweredMessageOutlivesASilentGC(t *testing.T) {
	var logs bytes.Buffer
	rf := lostSetup(t, func(o *Options) { o.Logger = slog.New(slog.NewTextHandler(&logs, nil)) })
	var at []time.Time
	silent := notTaken
	silent.After = func(*httptest.ResponseRecorder) { at = append(at, rf.clock.Now()) }
	postSteps(rf, slices.Repeat([]fakegc.PostStep{silent}, 1000)...)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(time.Hour)
	if c := rf.change(t, messageName); c.Status != "intent" || rf.l.Unresolved[messageName] != nil {
		t.Fatalf("given up: %s %q", c.Status, c.Reason)
	}
	if n := len(at); n < 55 || n > 70 {
		t.Fatalf("%d POSTs in an hour, want about one a minute", n)
	}
	for i := 2; i < len(at); i++ {
		gap, before := at[i].Sub(at[i-1]), at[i-1].Sub(at[i-2])
		if gap > time.Minute+10*time.Second || i > 10 && gap < time.Minute || gap+5*time.Second < before {
			t.Fatalf("POST %d came %v after the one before, that one after %v", i, gap, before)
		}
	}
	if n := strings.Count(logs.String(), "in doubt"); n != 1 {
		t.Fatalf("logged %d times", n)
	}
	mails := rf.raises.list()
	if len(mails) != 1 || mails[0].To != seatName || mails[0].Ended {
		t.Fatalf("mails while it waits: %+v", mails)
	}
	for _, want := range []string{"gc did not answer", "may already have", "possible repeat", "gc gchat read --space " + space} {
		if !strings.Contains(mails[0].Body, want) {
			t.Errorf("the mail does not say %q:\n%s", want, mails[0].Body)
		}
	}
	postSteps(rf)
	rf.pass(2 * time.Minute)
	if c := rf.change(t, messageName); c.Status != "committed" || len(rf.raises.list()) != 1 {
		t.Fatalf("gc is back: %s %q, mails %d", c.Status, c.Reason, len(rf.raises.list()))
	}
}

// The second POST, sent at once on fresh proof, has no clear answer either.
func TestAnUnclearSecondPostIsNoEnd(t *testing.T) {
	for _, word := range []string{"failed", "held", "partial", "http_500", "http_302", "city_stopped", "no_answer", "no_status", "pending_without_receipt"} {
		t.Run(word, func(t *testing.T) {
			rf := lostSetup(t)
			proven(t, rf)
			second, away := fakegc.PostStep{}, false
			switch word {
			case "http_500":
				second.HTTPStatus = 500
			case "http_302":
				second.HTTPStatus = 302
			case "no_answer":
				second = notTaken
			case "city_stopped":
				away = true
			case "no_status":
				second.HTTPStatus, second.After = 500, func(out *httptest.ResponseRecorder) { out.Code = 200; out.Body.Reset(); out.Body.WriteString("{}") }
			case "pending_without_receipt":
				second.HTTPStatus, second.After = 500, func(out *httptest.ResponseRecorder) {
					out.Code = 200
					out.Body.Reset()
					out.Body.WriteString(`{"delivery":{"status":"pending"}}`)
				}
			default:
				rf.script(wire.Delivery{Status: word})
			}
			if away {
				rf.gc.Configure(func(s *fakegc.Server) {
					s.Health = func(w http.ResponseWriter, r *http.Request) {
						rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning = true })
						healthAnswer(`{"uptime_sec":3600}`)(w, r)
					}
				})
			}
			postSteps(rf, notTaken, second)
			_, _ = rf.p.Handle(context.Background(), event("lost", "message.created", message()))
			rf.pass(20 * time.Second)
			rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning = false })
			rf.pass(2 * time.Minute)
			c := rf.change(t, messageName)
			got := rf.posts(messageName)
			if c.Status != "committed" || c.Reason != "delivered" || !marked(got[len(got)-1]) {
				t.Fatalf("%s %q after %d POSTs", c.Status, c.Reason, len(got))
			}
			if away {
				return
			}
			if len(got) != 3 || marked(got[1]) {
				t.Fatalf("%d POSTs, the second marked: %v", len(got), marked(got[1]))
			}
		})
	}
}

// interrupt stops the adapter after a POST left it and before its end is saved.
func (rf *retryFixture) interrupt(t *testing.T) {
	t.Helper()
	posted := false
	rf.p.opts.Save = func(l *ledger.Ledger) error {
		if posted {
			return errors.New("stopped")
		}
		if c := l.Changes[messageName]; c != nil && c.Attempts > 0 {
			posted = true
		}
		return l.Save(rf.opts.LedgerPath)
	}
	if _, err := rf.p.Handle(t.Context(), event("lost", "message.created", message())); err == nil {
		t.Fatal("the adapter was not interrupted")
	}
	rf.restart(t)
}

// The adapter restarts in the middle of a POST.
func TestAPostCutOffByARestartOfTheAdapter(t *testing.T) {
	t.Run("the seat has it", func(t *testing.T) {
		rf := lostSetup(t)
		rf.interrupt(t)
		rf.gc.Restart(nil)
		rf.seatIsGiven(t, messageName)
		rf.pass(5 * time.Minute)
		rf.wantDelivered(t, messageName, 1)
	})
	t.Run("the seat has it not", func(t *testing.T) {
		rf := lostSetup(t)
		postSteps(rf, notTaken)
		rf.interrupt(t)
		rf.pass(time.Minute)
		rf.wantDelivered(t, messageName, 2)
		if got := rf.posts(messageName); !marked(got[1]) {
			t.Fatalf("second copy:\n%s", got[1].Text)
		}
	})
}

// A restart of the adapter while the message waits keeps the mark, the order
// and the one mail, and looks in the log again before it posts.
func TestAnUnansweredMessageOutlivesARestartOfTheAdapter(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, slices.Repeat([]fakegc.PostStep{notTaken}, 100)...)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(10 * time.Minute)
	posts := len(rf.posts(messageName))
	rf.restart(t)
	rf.seatIsGiven(t, messageName)
	rf.pass(10 * time.Minute)
	rf.wantDelivered(t, messageName, posts)
	if len(rf.raises.list()) != 0 {
		t.Fatalf("mailed again after the restart: %+v", rf.raises.list())
	}
}

// gc restarts in the middle. It then knows neither the message nor a receipt it
// gave, so each further copy would be pasted.
func TestAPostCutOffByARestartOfGC(t *testing.T) {
	t.Run("not taken", func(t *testing.T) {
		rf := lostSetup(t)
		step := notTaken
		step.After = func(*httptest.ResponseRecorder) { rf.gc.Restart(nil) }
		postSteps(rf, step)
		handle(t, rf.fixture, event("lost", "message.created", message()))
		rf.pass(time.Minute)
		rf.wantDelivered(t, messageName, 2)
	})
	for _, seen := range []bool{true, false} {
		name, posts := "a repeat's receipt is forgotten and the seat has the message", 2
		if !seen {
			name, posts = "a repeat's receipt is forgotten", 3
		}
		t.Run(name, func(t *testing.T) {
			rf := lostSetup(t)
			postSteps(rf, notTaken)
			rf.script(wire.Delivery{Status: "pending"})
			handle(t, rf.fixture, event("lost", "message.created", message()))
			rf.pass(30 * time.Second)
			if c := rf.change(t, messageName); c.Status != "pending" || c.ReceiptID == "" {
				t.Fatalf("after the repeat: %s %q", c.Status, c.Reason)
			}
			rf.gc.Restart(nil)
			if seen {
				rf.seatIsGiven(t, messageName)
			}
			rf.pass(2 * time.Minute)
			rf.wantDelivered(t, messageName, posts)
		})
	}
}

// The room's order holds while its first message waits for proof, and another
// room does not wait for it.
func TestAnUnansweredMessageKeepsTheRoomsOrder(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, notTaken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	handle(t, rf.fixture, event("second", "message.created", secondMessage()))
	handle(t, rf.fixture, otherEvent("elsewhere"))
	rf.pass(time.Minute)
	want := []string{messageName, otherMessage().Name, messageName, secondMessage().Name}
	if got := postedIDs(rf.fixture); !slices.Equal(got, want) {
		t.Fatalf("posted %v, want %v", got, want)
	}
	if got := rf.posts(secondMessage().Name); marked(got[0]) {
		t.Fatal("the message that only waited says it may be a repeat")
	}
}

// What its sender withdrew is not posted again, and needs no operator's mail.
func TestAWithdrawnUnansweredMessageIsNotPostedAgain(t *testing.T) {
	for _, kind := range []string{"message.deleted", "message.updated"} {
		t.Run(kind, func(t *testing.T) {
			rf := lostSetup(t)
			postSteps(rf, notTaken)
			handle(t, rf.fixture, event("lost", "message.created", message()))
			m := message()
			m.Text, m.LastUpdateTime = "corrected", "2026-10-22T10:01:00Z"
			handle(t, rf.fixture, event("later", kind, m))
			rf.pass(5 * time.Minute)
			if got := rf.posts(messageName); len(got) != 1 {
				t.Fatalf("posted %d times", len(got))
			}
			if c := rf.change(t, messageName); c.Cause != "withdrawn" {
				t.Fatalf("ended %s %q, cause %q", c.Status, c.Reason, c.Cause)
			}
			corrected := 0
			for _, post := range rf.gc.Inbound() {
				if strings.Contains(post.Text, "corrected") {
					corrected++
				}
			}
			if (corrected == 1) != (kind == "message.updated") || len(rf.raises.list()) != 0 {
				t.Fatalf("the edit's own turn: %d, mails: %d", corrected, len(rf.raises.list()))
			}
		})
	}
}

// A withdrawn message the seat was given counts as delivered: its withdrawal
// follows as an act of its own.
func TestAWithdrawnMessageTheSeatHasIsDelivered(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, taken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.seatIsGiven(t, messageName)
	m := message()
	m.LastUpdateTime = "2026-10-22T10:01:00Z"
	handle(t, rf.fixture, event("later", "message.deleted", m))
	rf.pass(time.Minute)
	rf.wantDelivered(t, messageName, 1)
}

// gc's definite refusal of a repeat stays a refusal.
func TestARefusedRepeatStaysARefusal(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, notTaken, fakegc.PostStep{HTTPStatus: 422})
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(10 * time.Minute)
	c := rf.change(t, messageName)
	if c.Status != "unresolved" || c.Reason != "gc rejected the POST: HTTP 422 validation-failed" || len(rf.posts(messageName)) != 2 {
		t.Fatalf("%s %q after %d POSTs", c.Status, c.Reason, len(rf.posts(messageName)))
	}
	got := rf.raises.list()
	if len(got) != 1 || !got[0].Ended || got[0].To != "" {
		t.Fatalf("mails: %+v", got)
	}
	if !strings.Contains(got[0].Body, "may already have") || strings.Contains(got[0].Body, "did not reach the agent") {
		t.Fatalf("the mail hides that the first copy is unknown:\n%s", got[0].Body)
	}
}

// An owner is told at once only of a message that surely did not arrive. A
// refused repeat says nothing of the first copy, after a restart neither.
func TestARefusedRepeatIsNoSureFailure(t *testing.T) {
	for _, restart := range []bool{false, true} {
		rf := lostSetup(t)
		lines, dir := 0, t.TempDir()
		notices := func() *neversilent.Engine {
			ns, err := neversilent.New(neversilent.Options{Enabled: true, Path: filepath.Join(dir, "state.json"), Now: rf.clock.Now,
				Post: func(context.Context, neversilent.Message, string) error { lines++; return nil }})
			if err != nil {
				t.Fatal(err)
			}
			return ns
		}
		rf.opts.NeverSilent = notices()
		rf.rebuild(t)
		if err := rf.opts.NeverSilent.Track(neversilent.Message{ID: messageName, Conversation: space, Created: rf.clock.Now()}); err != nil {
			t.Fatal(err)
		}
		postSteps(rf, notTaken, fakegc.PostStep{HTTPStatus: 422})
		handle(t, rf.fixture, event("lost", "message.created", message()))
		rf.pass(20 * time.Second)
		if c := rf.change(t, messageName); c.Status != "unresolved" {
			t.Fatalf("%s %q", c.Status, c.Reason)
		}
		if restart {
			rf.opts.NeverSilent = notices()
			rf.restart(t)
			rf.poll(t)
		}
		if err := rf.opts.NeverSilent.Poll(context.Background()); err != nil || lines != 0 {
			t.Fatalf("restart %t: told %d times at once, %v", restart, lines, err)
		}
	}
}

// A day without an answer and without proof ends it, as every waiting message:
// one mail to the identity's agent says where the text lies.
func TestADayWithoutAnyProofEndsInOneMail(t *testing.T) {
	t.Run("the room has a seat of its own", func(t *testing.T) { checkADayWithoutProof(t, seatName) })
	t.Run("its seat is the identity's agent", func(t *testing.T) { checkADayWithoutProof(t, "") })
}

func checkADayWithoutProof(t *testing.T, seat string) {
	rf := lostSetup(t)
	if seat == "" {
		rf.gc.Configure(func(s *fakegc.Server) {
			s.Seats[space] = "mayor"
			s.SessionLogs["mayor"] = []json.RawMessage{}
		})
	}
	postSteps(rf, slices.Repeat([]fakegc.PostStep{notTaken}, 5000)...)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	for rf.clock.Now().Before(retryStart.Add(24*time.Hour - 30*time.Minute)) {
		rf.clock.Add(30 * time.Minute)
		_ = rf.p.Poll(context.Background())
	}
	if c := rf.change(t, messageName); c.Status != "intent" {
		t.Fatalf("within the day: %s %q", c.Status, c.Reason)
	}
	rf.clock.Add(28 * time.Minute)
	rf.pass(3 * time.Minute)
	c := rf.change(t, messageName)
	if c.Status != "unresolved" || c.Reason != "not delivered within the retry bound" || c.Cause != "unanswered" {
		t.Fatalf("%s %q, cause %q", c.Status, c.Reason, c.Cause)
	}
	got := rf.raises.list()
	if len(got) != 2 || got[0].Ended || got[0].To != seat || !got[1].Ended || got[1].To != "" {
		t.Fatalf("mails: %+v", got)
	}
	for _, want := range []string{"unanswered", "Where its text lies", "gc gchat resolve " + messageName + " --accept"} {
		if !strings.Contains(got[1].Body, want) {
			t.Errorf("the end mail does not say %q:\n%s", want, got[1].Body)
		}
	}
}

// gc defers every repeat for a day, and the first copy is still unknown. The end
// keeps gc's last word, which says what to clear, and the mail tells of the
// unanswered POST beside it. A room whose history is retired before that mail
// went out keeps it.
func TestTheEndOfADoubtNamesTheUnansweredPost(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, notTaken)
	rf.script(repeat(200, failedWith(draftDeferred))...)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.raises.setFail(errors.New("mail refused"))
	for rf.clock.Now().Before(retryStart.Add(24*time.Hour + 40*time.Minute)) {
		rf.clock.Add(20 * time.Minute)
		_ = rf.p.Poll(context.Background())
	}
	if c := rf.change(t, messageName); c.Status != "unresolved" || c.Cause != causeDraftDeferred || c.Reason != reasonRetryBound {
		t.Fatalf("%s %q, cause %q", c.Status, c.Reason, c.Cause)
	}
	mails := rf.raises.list()
	if last := mails[len(mails)-1]; !last.Ended || !strings.Contains(last.Body, causeMeaning[causeDraftDeferred]) || !strings.Contains(last.Body, "may already have") {
		t.Fatalf("the end mail:\n%s", last.Body)
	}
	rf.l.HistoryFloor = rf.clock.Now()
	RetireSpaceHistory(rf.l, rf.opts.Config, space, nil)
	if c := rf.l.Unresolved[messageName]; c == nil || !c.RaisedEnd.IsZero() || !rf.p.mailDue(rf.l, c, rf.clock.Now()) {
		t.Fatalf("the notice of the end is gone: %+v", c)
	}
}

// A log gc cannot show for a moment proves nothing: gc is often away when it
// loses an answer. The copy waits two minutes for a log, and no longer.
func TestARepeatWaitsForALogThatCannotBeRead(t *testing.T) {
	rf := lostSetup(t)
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs = nil })
	postSteps(rf, notTaken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(110 * time.Second)
	if n := len(rf.posts(messageName)); n != 1 {
		t.Fatalf("posted %d times in two minutes without a look at the log", n)
	}
	rf.pass(30 * time.Second)
	rf.wantDelivered(t, messageName, 2)

	rf = lostSetup(t)
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs = nil })
	postSteps(rf, taken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.gc.Restart(nil)
	rf.pass(time.Minute)
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs = map[string][]json.RawMessage{seatName: {}} })
	rf.seatIsGiven(t, messageName)
	rf.pass(5 * time.Minute)
	rf.wantDelivered(t, messageName, 1)
}

// gc is away for longer than a copy waits for a log. Nothing is posted then,
// by whichever worker: a POST could not land, and once gc is back the log can
// say that the agent has the message. gc forgot it with its restart.
func TestAfterAnOutageTheLogIsReadBeforeACopyGoesOut(t *testing.T) {
	for _, order := range []string{"look, then pass", "pass, then look"} {
		t.Run(order, func(t *testing.T) {
			rf := lostSetup(t)
			postSteps(rf, taken)
			handle(t, rf.fixture, event("lost", "message.created", message()))
			rf.seatIsGiven(t, messageName)
			rf.gc.Restart(nil)
			away := func(away bool) { rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning = away }) }
			away(true)
			for range 40 {
				rf.clock.Add(5 * time.Second)
				// The service must know, to say so and to register again.
				if err := rf.p.SettleUnanswered(context.Background()); !errors.Is(err, ErrUnavailable) {
					t.Fatalf("the look without a gc: %v", err)
				}
				if order == "pass, then look" {
					_ = rf.p.Pass(context.Background())
				}
			}
			away(false)
			_ = rf.p.Pass(context.Background())
			if n := len(rf.posts(messageName)); n != 1 {
				t.Fatalf("%d POSTs of a message the log shows", n)
			}
			rf.pass(time.Minute)
			rf.wantDelivered(t, messageName, 1)
		})
	}
}

// gc is back, and its first answers about the log fail: the wait for the log
// starts there, not with the outage.
func TestTheWaitForALogStartsWhenGCIsBack(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, taken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.gc.Restart(nil)
	rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning = true })
	rf.pass(10 * time.Minute)
	rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning, s.SessionLogs = false, nil })
	rf.pass(time.Minute)
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs = map[string][]json.RawMessage{seatName: {}} })
	rf.seatIsGiven(t, messageName)
	rf.pass(time.Minute)
	rf.wantDelivered(t, messageName, 1)
}

// A day during which gc is away ends the message too.
func TestADayWithoutGCEndsTheDoubt(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, notTaken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning = true })
	rf.clock.Add(24 * time.Hour)
	_ = rf.p.Poll(context.Background())
	if c := rf.change(t, messageName); c.Status != "unresolved" || c.Reason != reasonRetryBound || len(rf.posts(messageName)) != 1 {
		t.Fatalf("%s %q after %d POSTs", c.Status, c.Reason, len(rf.posts(messageName)))
	}
}

// Another room's POST holds the gate while the look's answer gets old. The
// first copy can have come since: it is looked for again before a copy goes.
func TestAnOldLookAllowsNoCopy(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, taken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.gc.Restart(nil)
	rf.clock.Add(time.Minute)
	if err := rf.p.enter(t.Context()); err != nil {
		t.Fatal(err)
	}
	reads := func() (n int) { rf.gc.Configure(func(s *fakegc.Server) { n = s.LogReads }); return }
	before, done := reads(), make(chan error, 1)
	go func() { done <- rf.p.SettleUnanswered(context.Background()) }()
	for deadline := time.Now().Add(5 * time.Second); reads() == before && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // the look is over, and waits for the gate
	rf.clock.Add(2 * time.Minute)
	rf.seatIsGiven(t, messageName)
	rf.p.leave()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rf.pass(time.Minute)
	rf.wantDelivered(t, messageName, 1)
}

// gc hangs on each POST for two minutes, in three rooms. Each room's message
// gets its turn: the oldest do not keep the newest waiting for the whole day.
func TestHangingRoomsTakeTurns(t *testing.T) {
	rf := lostSetup(t)
	hang := notTaken
	hang.After = func(*httptest.ResponseRecorder) { rf.clock.Add(2 * time.Minute) }
	postSteps(rf, slices.Repeat([]fakegc.PostStep{hang}, 1000)...)
	third := otherMessage()
	third.Name, third.Space = "spaces/third/messages/four", &api.Space{Name: "spaces/third", SpaceType: "SPACE"}
	rf.gc.Configure(func(s *fakegc.Server) { s.Seats["spaces/third"] = seatName })
	handle(t, rf.fixture, event("one", "message.created", message()))
	handle(t, rf.fixture, otherEvent("two"))
	handle(t, rf.fixture, &puller.Event{PubSubID: "three", Changes: []puller.Change{{Kind: "message.created", Message: third, Space: "spaces/third"}}})
	rf.pass(2 * time.Hour)
	for _, id := range []string{messageName, otherMessage().Name, third.Name} {
		if n := len(rf.posts(id)); n < 10 {
			t.Errorf("%s was posted %d times in two hours", id, n)
		}
	}
}

// The day is over before anybody could look: the adapter was down, or the
// message waited behind another. It is still looked for before it ends.
func TestTheDaysEndLooksOnceMore(t *testing.T) {
	t.Run("the adapter was down", func(t *testing.T) {
		rf := lostSetup(t)
		postSteps(rf, taken)
		handle(t, rf.fixture, event("lost", "message.created", message()))
		rf.seatIsGiven(t, messageName)
		rf.gc.Restart(nil)
		rf.clock.Add(25 * time.Hour)
		rf.restart(t)
		if err := rf.p.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		rf.pass(time.Minute)
		rf.wantDelivered(t, messageName, 1)
	})
	t.Run("it waited its turn", func(t *testing.T) {
		rf := lostSetup(t)
		postSteps(rf, fakegc.PostStep{}, taken)
		rf.script(append([]wire.Delivery{{Status: "pending"}, {Status: "delivered"}}, repeat(3000, failedWith(draftDeferred))...)...)
		handle(t, rf.fixture, event("first", "message.created", message()))
		handle(t, rf.fixture, event("lost", "message.created", secondMessage()))
		rf.gc.SetReceipt(rf.change(t, messageName).ReceiptID, wire.ReceiptResponse{State: "concluded", Delivery: failedWith(draftDeferred)})
		if err := rf.p.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		rf.seatIsGiven(t, secondMessage().Name)
		rf.clock.Add(25 * time.Hour)
		if err := rf.p.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		rf.pass(time.Minute)
		if c := rf.change(t, messageName); c.Status != "unresolved" {
			t.Fatalf("the first message: %s %q", c.Status, c.Reason)
		}
		rf.wantDelivered(t, secondMessage().Name, 1)
	})
}

// A POST that hangs does not hold up the looks for the messages gc queued.
func TestAHangingPostLeavesTheQueuedLooksAlone(t *testing.T) {
	rf := lostSetup(t)
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[seatSession] = []json.RawMessage{} })
	other := otherEvent("queued")
	rf.script(wire.Delivery{Status: "pending"})
	handle(t, rf.fixture, other)
	rf.conclude(t, otherMessage().Name, queuedFor(seatSession))
	entered, release := make(chan struct{}), make(chan struct{})
	hang := notTaken
	hang.After = func(*httptest.ResponseRecorder) { close(entered); <-release }
	postSteps(rf, notTaken, hang)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.clock.Add(time.Minute)
	done := make(chan error, 1)
	go func() { done <- rf.p.SettleUnanswered(context.Background()) }()
	<-entered
	reads := func() (n int) { rf.gc.Configure(func(s *fakegc.Server) { n = s.LogReads }); return }
	before := reads()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_ = rf.p.SettleQueued(ctx) // what it finds waits for the gate
	if reads() == before {
		t.Error("no look for the queued message while the POST hangs")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// gc says that a fragment is in the terminal, and answers no POST after it.
// Each copy can add another fragment, so the limit of four POSTs holds.
func TestAFragmentBoundsThePostsOfADoubt(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, append([]fakegc.PostStep{notTaken, {}}, slices.Repeat([]fakegc.PostStep{taken}, 100)...)...)
	rf.script(repeat(100, wire.Delivery{Status: "partial"})...)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(10 * time.Minute)
	if c := rf.change(t, messageName); c.Status != "unresolved" || c.Reason != reasonExhausted || !c.Fragment || len(rf.posts(messageName)) != firstPOSTs {
		t.Fatalf("%s %q, fragment %t, after %d POSTs", c.Status, c.Reason, c.Fragment, len(rf.posts(messageName)))
	}
	if got := rf.raises.list(); len(got) == 0 || !got[len(got)-1].Ended || !strings.Contains(got[len(got)-1].Body, "clear the fragment first") {
		t.Fatalf("mails: %+v", got)
	}
}

// The two minutes are waited once, not before every copy.
func TestALogThatStaysUnreadableIsWaitedForOnce(t *testing.T) {
	rf := lostSetup(t)
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs = nil })
	silent := notTaken
	silent.After = func(*httptest.ResponseRecorder) {
		// The service looks while a POST is under way.
		if err := rf.p.SettleUnanswered(context.Background()); err != nil {
			t.Error(err)
		}
	}
	postSteps(rf, slices.Repeat([]fakegc.PostStep{silent}, 100)...)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(20 * time.Minute)
	if n := len(rf.posts(messageName)); n < 18 || n > 25 {
		t.Fatalf("%d POSTs in twenty minutes, want about one a minute", n)
	}
}

// Nobody is bound to the room, so there is no log to look in and no proof to
// wait for: the copy goes at once.
func TestARepeatToARoomWithoutASeatDoesNotWait(t *testing.T) {
	rf := lostSetup(t)
	rf.gc.Configure(func(s *fakegc.Server) { s.Seats = nil })
	postSteps(rf, notTaken)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.pass(15 * time.Second)
	rf.wantDelivered(t, messageName, 2)
}

// The first copy can come while the message waits behind an earlier one of its
// room. It is looked for when its turn comes, and not posted.
func TestARepeatThatWaitsItsTurnIsLookedForThen(t *testing.T) {
	rf := lostSetup(t)
	postSteps(rf, fakegc.PostStep{}, notTaken)
	rf.script(append([]wire.Delivery{{Status: "pending"}}, repeat(100, failedWith(draftDeferred))...)...)
	handle(t, rf.fixture, event("first", "message.created", message()))
	handle(t, rf.fixture, event("lost", "message.created", secondMessage()))
	rf.gc.SetReceipt(rf.change(t, messageName).ReceiptID, wire.ReceiptResponse{State: "concluded", Delivery: failedWith(draftDeferred)})
	if err := rf.p.Pass(t.Context()); err != nil { // the refusal is known before the second is due
		t.Fatal(err)
	}
	rf.pass(10 * time.Minute)
	if c := rf.change(t, secondMessage().Name); c.Status != "intent" || len(rf.posts(secondMessage().Name)) != 1 {
		t.Fatalf("while the first message is refused: %s %q, %d POSTs", c.Status, c.Reason, len(rf.posts(secondMessage().Name)))
	}
	rf.seatIsGiven(t, secondMessage().Name)
	rf.gc.Restart(nil)
	rf.script()
	rf.pass(2 * time.Minute)
	rf.wantDelivered(t, secondMessage().Name, 1)
	if c := rf.change(t, messageName); c.Status != "committed" {
		t.Fatalf("the first message: %s %q", c.Status, c.Reason)
	}
}

// An owner who asked for it (never silent) hears after three minutes that the
// agent cannot read them. A message that lands sooner says nothing.
func TestAnUnansweredMessageDoesNotLeaveAnOwnerInSilence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		away  int
		lines int
	}{{"gc is back within a minute", 1, 0}, {"gc stays away", 10, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			rf := lostSetup(t)
			lines := 0
			ns, err := neversilent.New(neversilent.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "state.json"), Now: rf.clock.Now,
				Post: func(context.Context, neversilent.Message, string) error { lines++; return nil }})
			if err != nil {
				t.Fatal(err)
			}
			rf.opts.NeverSilent = ns
			rf.rebuild(t)
			if err := ns.Track(neversilent.Message{ID: messageName, Conversation: space, Created: rf.clock.Now()}); err != nil {
				t.Fatal(err)
			}
			postSteps(rf, slices.Repeat([]fakegc.PostStep{notTaken}, 100)...)
			handle(t, rf.fixture, event("lost", "message.created", message()))
			for minute := range 20 {
				if minute == tc.away {
					postSteps(rf)
				}
				rf.pass(time.Minute)
				if err := ns.Poll(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if c := rf.change(t, messageName); c.Status != "committed" || lines != tc.lines {
				t.Fatalf("%s %q, the owner was told %d times", c.Status, c.Reason, lines)
			}
		})
	}
}
