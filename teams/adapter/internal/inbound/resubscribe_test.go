package inbound

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"teams-adapter/internal/config"
	"teams-adapter/internal/token"
)

const end = "DELETE /v1.0/subscriptions/sub"

// unproven sends the notice of m without Microsoft's proof token, as
// Microsoft does for an app that is limited to chosen accounts.
func (f *fixture) unproven(id int, m object) {
	f.notice(id, m, "created")
	delete(f.rows[len(f.rows)-1]["payload"].(object), "validationTokens")
}

// resubscribe is one cycle that somebody has asked for.
func (f *fixture) resubscribe() (Resubscribed, error) {
	f.t.Helper()
	answer := make(chan Resubscribed, 1)
	f.r.ask = answer
	err := f.r.cycle(f.t.Context())
	select {
	case got := <-answer:
		return got, err
	default:
		f.t.Fatalf("the cycle gave no answer, its error is %v", err)
		return Resubscribed{}, err
	}
}

func (f *fixture) onDisk() string {
	f.t.Helper()
	data, err := os.ReadFile(f.r.path)
	must(f.t, err)
	return string(data)
}

// ask is somebody who runs the command while the service runs.
func (q *quiet) ask(wait time.Duration) Resubscribed {
	q.t.Helper()
	return q.askUntil(context.Background(), wait)
}

func (q *quiet) askUntil(ctx context.Context, wait time.Duration) (got Resubscribed) {
	q.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = q.r.Resubscribe(ctx)
	}()
	q.pass(wait)
	select {
	case <-done:
	default:
		q.t.Fatalf("no answer within %v", wait)
	}
	return got
}

// Microsoft allows one such subscription, so the old one ends first. What was
// made for it is still taken for four hours.
func TestResubscribeEndsTheOldOneAndMakesANewOne(t *testing.T) {
	for name, gone := range map[string]bool{"204": false, "404": true} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.one = true
			f.now = f.now.Add(20 * time.Minute) // nothing is due
			f.poll()
			old := f.r.s.ClientState
			f.gone, f.events = gone, nil
			got, err := f.resubscribe()
			must(t, err)
			if !got.Done || !got.Ended || got.Reason != "" || !got.Expires.Equal(f.now.Add(23*time.Hour)) {
				t.Errorf("the answer is %+v", got)
			}
			if want := []string{end, "GET /v1/addresses", "PUT /v1/client-states", create}; len(f.events) < 4 || !slices.Equal(f.events[:4], want) {
				t.Errorf("the box asked %v, want %v first", f.events, want)
			}
			if f.count(end) != 1 || f.count(create) != 1 || f.count(renew) != 0 {
				t.Errorf("the box asked %v", f.events)
			}
			if s := f.r.s; s.Subscription != "sub" || s.ClientState == old || s.ClientState != f.sub["clientState"] || s.Owed ||
				len(s.Retiring) != 1 || s.Retiring[0].State != old || !s.Retiring[0].Until.Equal(f.now.Add(4*time.Hour)) {
				t.Error("the state does not hold the new subscription and the old value for four hours")
			}
			for _, state := range []string{old, f.r.s.ClientState} {
				if !slices.Contains(f.hashes, fmt.Sprintf("%x", sha256.Sum256([]byte(state)))) {
					t.Error("the ingress does not take both values")
				}
			}
		})
	}
}

func TestARefusedEndChangesNothing(t *testing.T) {
	for _, code := range []int{200, 202, 302, 400, 403, 429, 500, 503} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f := setup(t)
			f.now = f.now.Add(20 * time.Minute)
			f.poll()
			before := f.onDisk()
			// The ingress is away, so nothing else in the cycle saves the state.
			f.fail, f.failCode, f.drop, f.events = end, code, "GET /v1/inbox", nil
			got, _ := f.resubscribe()
			if got.Done || got.Ended || !strings.Contains(got.Reason, "HTTP "+strconv.Itoa(code)) || !strings.Contains(got.Reason, "nothing was changed") {
				t.Errorf("the answer is %+v", got)
			}
			if f.count(end) != 1 || f.count(create)+f.count(renew) != 0 || f.gone {
				t.Errorf("the box asked %v", f.events)
			}
			if f.onDisk() != before {
				t.Error("the state file is another one")
			}
			f.mu.Lock()
			f.drop = ""
			f.mu.Unlock()
			f.poll()
			if f.onDisk() != before || f.count(create)+f.count(renew) != 0 {
				t.Errorf("a cycle later the state is another one, or Microsoft was asked again: %v", f.events)
			}
			// It ended nothing, so it does not count as a use.
			f.fail = ""
			if got, err := f.resubscribe(); err != nil || !got.Done {
				t.Errorf("the next one: %+v, %v", got, err)
			}
		})
	}
}

// The disk is full when the refusal has to be written down. The answer says so,
// and the service goes on as if nobody had asked.
func TestARefusedEndThatCannotBeWrittenDownIsSaidAsItIs(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(20 * time.Minute)
	f.poll()
	before := f.onDisk()
	f.fail, f.failCode, f.events = end, 403, nil
	f.r.sync = func(*os.File) error {
		if f.count(end) > 0 {
			return errors.New("full")
		}
		return nil
	}
	got, err := f.resubscribe()
	if err == nil || got.Done || got.Ended || !strings.Contains(got.Reason, "HTTP 403") || !strings.Contains(got.Reason, "state file") ||
		strings.Contains(got.Reason, "nothing was changed") {
		t.Errorf("%+v, %v", got, err)
	}
	f.r.sync = func(*os.File) error { return nil }
	f.poll()
	if f.onDisk() != before || f.count(end) != 1 || f.count(create)+f.count(renew) != 0 {
		t.Errorf("a cycle later the state is another one, or Microsoft was asked again: %v", f.events)
	}
}

// The service is killed after Microsoft has ended the old subscription. The
// state file is the one of that moment, and nothing goes out any more.
func TestAServiceKilledAfterTheEndMakesTheNewOneAtItsStart(t *testing.T) {
	for _, at := range []string{end, "GET /v1/addresses", create} {
		t.Run("at "+at, func(t *testing.T) {
			f := setup(t)
			f.one = true
			for id := 1; id <= 3; id++ {
				f.now = f.now.Add(time.Minute)
				m := f.message(strconv.Itoa(id))
				f.messages = append(f.messages, m)
				f.unproven(id, m)
			}
			m := f.message("4")
			m["chatId"] = "second"
			f.began = append(f.began, m)
			f.unproven(4, m)
			f.r.s.LastExtra = f.now // the command's own look has to bring that chat
			f.poll()
			if len(f.sent) != 0 || f.r.s.Drops["token missing"] != 4 {
				t.Fatalf("gc has %v, drops %v", f.arrived(), f.r.s.Drops)
			}
			var disk string
			f.events = nil
			f.seen = func(event string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				if event == at && disk == "" {
					disk = f.onDisk()
					f.gone = true
				}
				if disk != "" {
					panic(http.ErrAbortHandler)
				}
			}
			got, _ := f.resubscribe()
			ends := f.count(end)
			f.mu.Lock()
			f.seen, f.events = nil, nil
			left := disk
			f.mu.Unlock()
			if got.Done || left == "" || ends != 1 {
				t.Fatalf("not killed at %s: %+v", at, got)
			}
			must(t, os.WriteFile(f.r.path, []byte(left), 0600))
			f.restart()
			f.poll()
			if f.gone || f.count(create) != 1 || f.count(end) != 0 || f.r.s.Subscription != "sub" {
				t.Errorf("after the start the box asked %v", f.events)
			}
			got4 := f.arrived()
			if n := len(got4); n > 0 && got4[0] == "teams:second/4" { // of two chats either comes first
				got4 = append(got4[1:], got4[0])
			}
			if !slices.Equal(got4, append(numbers(3), "teams:second/4")) {
				t.Errorf("gc got %v", got4)
			}
		})
	}
}

// The chats' history has what was dropped before: in a chat that the box
// knows, and in one that began since the day's looks at the list of chats. The
// automatic look was used before the command, and the command does not give it
// back.
func TestDroppedLinesComeInOnceEachInOrder(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.one = true
		q.r.s.LastExtra = q.now
		var lines []object
		for i := range 6 {
			m := q.message(strconv.Itoa(i + 1))
			if i < 3 {
				q.messages = append(q.messages, m)
			} else {
				m["chatId"] = "second"
				q.began = append(q.began, m)
			}
			q.lines++
			q.unproven(q.lines, m)
			q.wake()
			q.pass(time.Minute)
			lines = append(lines, m)
		}
		q.pass(time.Hour)
		if len(q.sent) != 0 || q.r.s.Drops["token missing"] != 6 {
			t.Fatalf("gc has %v, drops %v", q.arrived(), q.r.s.Drops)
		}
		if got := q.ask(time.Second); !got.Done {
			t.Fatalf("the answer is %+v", got)
		}
		q.pass(time.Minute)
		check := func(when string) {
			t.Helper()
			var known, second []string
			for _, id := range q.arrived() {
				if late, ok := strings.CutPrefix(id, "teams:second/"); ok {
					second = append(second, late)
				} else {
					known = append(known, id)
				}
			}
			if !slices.Equal(known, []string{"1", "2", "3"}) || !slices.Equal(second, []string{"4", "5", "6"}) {
				t.Errorf("%s gc had %v and %v", when, known, second)
			}
		}
		check("a minute later")
		looks := q.count(list)
		for _, m := range lines {
			q.tell(m)
		}
		q.pass(time.Minute)
		if n := q.count(list); n != looks {
			t.Errorf("%d more looks at the list of chats after notices with the proof", n-looks)
		}
		q.pass(26 * time.Hour)
		check("after late notices and a day")
	})
}

// The command looks at the list of chats by itself. The automatic look between
// two daily ones is still there afterwards: at a company that has lifted the
// limit for some accounts only, the first notice with the proof brings a chat
// that began since then, before anybody has edited its line.
func TestTheCommandLeavesTheAutomaticLookAsItWas(t *testing.T) {
	for name, tc := range map[string]struct{ silent, gone bool }{
		"answered":                       {},
		"no answer, and it still stands": {silent: true},
		"no answer, and it has ended":    {silent: true, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			inNewChats(t, func(q *quiet) {
				q.one = true
				extra, looks := q.r.s.LastExtra, q.count(list)
				q.gone = tc.gone
				if tc.silent {
					q.hang = end
				}
				if got := q.ask(40 * time.Second); got.Done == tc.silent {
					t.Fatalf("the answer is %+v", got)
				}
				q.hang = ""
				q.pass(time.Minute)
				if q.count(list) != looks+1 || !q.r.s.LastExtra.Equal(extra) || q.r.s.Look {
					t.Errorf("%d looks by the command, the automatic one was at %v and is at %v", q.count(list)-looks, extra, q.r.s.LastExtra)
				}
				line := q.in("second", "1")
				line["body"] = object{"contentType": "text", "content": "as first written"}
				q.began = append(q.began, line)
				q.lines++
				q.unproven(q.lines, line)
				q.wake()
				q.pass(time.Minute)
				if got := q.arrived(); len(got) != 0 {
					t.Fatalf("without the proof gc got %v", got)
				}
				known := q.in(chat, "2")
				q.messages = append(q.messages, known)
				q.tell(known)
				q.pass(5 * time.Second)
				got := q.arrived()
				slices.Sort(got)
				if !slices.Equal(got, []string{"2", "teams:second/1"}) {
					t.Fatalf("after a notice with the proof gc got %v", got)
				}
				if !slices.ContainsFunc(q.sent, func(m object) bool { return strings.Contains(fmt.Sprint(m["text"]), "as first written") }) {
					t.Errorf("gc did not get the line as it was first written: %v", q.sent)
				}
				if q.count(list) != looks+2 {
					t.Errorf("%d looks, want the command's and the automatic one", q.count(list)-looks)
				}
			})
		})
	}
}

// A list that cannot be read does not use up the command's look.
func TestTheCommandsLookIsTriedAgain(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.r.s.LastExtra = q.now // the automatic one is spent
		line := q.in("second", "1")
		q.began = append(q.began, line)
		q.fail = list
		if got := q.ask(time.Second); !got.Done {
			t.Fatalf("the answer is %+v", got)
		}
		q.pass(5 * time.Second)
		if got := q.arrived(); len(got) != 0 {
			t.Fatalf("without the list gc got %v", got)
		}
		q.fail = ""
		q.pass(6 * time.Minute)
		if got := q.arrived(); !slices.Equal(got, []string{"teams:second/1"}) {
			t.Errorf("after the list was back gc got %v", got)
		}
	})
}

func TestResubscribeRefusesWithoutASubscription(t *testing.T) {
	f := setup(t)
	f.gone, f.fail = true, create
	f.now = f.now.Add(40 * time.Minute)
	if f.r.cycle(t.Context()) == nil || f.r.s.Subscription != "" {
		t.Fatal("the box still has a subscription")
	}
	f.events = nil
	got, _ := f.resubscribe()
	if got.Done || got.Ended || !strings.Contains(got.Reason, "no subscription") || f.count(end)+f.count(create) != 0 {
		t.Errorf("%+v, the box asked %v", got, f.events)
	}
}

// Ten minutes have to pass, over a restart too.
func TestResubscribeRefusesTenMinutesAfterTheLastUse(t *testing.T) {
	f := setup(t)
	if got, err := f.resubscribe(); err != nil || !got.Done {
		t.Fatalf("%+v, %v", got, err)
	}
	used, before := f.now, f.r.s.ClientState
	f.events = nil
	for _, passed := range []time.Duration{0, time.Minute, 10*time.Minute - time.Second} {
		f.now = used.Add(passed)
		f.restart()
		got, err := f.resubscribe()
		must(t, err)
		if got.Done || got.Ended || !strings.Contains(got.Reason, used.Add(10*time.Minute).Format(time.RFC3339)) {
			t.Errorf("after %v: %+v", passed, got)
		}
	}
	if f.count(end)+f.count(create)+f.count(renew) != 0 || f.r.s.ClientState != before {
		t.Errorf("the box asked %v", f.events)
	}
	f.now = used.Add(10 * time.Minute)
	if got, err := f.resubscribe(); err != nil || !got.Done || f.count(end) != 1 {
		t.Errorf("after ten minutes: %+v, %v", got, err)
	}
	// The clock was a day ahead at the last use. Nobody waits a day for that.
	f.now = f.now.Add(-24 * time.Hour)
	if got, _ := f.resubscribe(); !got.Done {
		t.Errorf("after the clock was set back: %+v", got)
	}
}

// The ingress takes eight values. The command ends no subscription that it
// could not replace, and leaves room for a replacement that comes by itself.
func TestResubscribeLeavesRoomAtTheIngress(t *testing.T) {
	f := setup(t)
	f.one = true
	first, done := f.now, 0
	for ; done < 12; done++ {
		f.events = nil
		got, err := f.resubscribe()
		must(t, err)
		if !got.Done {
			if got.Ended || f.count(end) != 0 || !strings.Contains(got.Reason, "nothing was changed") ||
				!strings.Contains(got.Reason, first.Add(4*time.Hour).Format(time.RFC3339)) {
				t.Errorf("after %d uses: %+v, the box asked %v", done, got, f.events)
			}
			break
		}
		f.now = f.now.Add(10 * time.Minute)
	}
	if done != 5 {
		t.Errorf("%d uses in two hours, want 5", done)
	}
	// Five minutes after the last use both limits hold. The later one is named.
	named := func(want time.Time) {
		t.Helper()
		if got, err := f.resubscribe(); err != nil || got.Ended || !strings.Contains(got.Reason, "from "+want.Format(time.RFC3339)+" on") {
			t.Errorf("want %v named: %+v, %v", want, got, err)
		}
	}
	f.now = f.now.Add(-5 * time.Minute)
	named(first.Add(4 * time.Hour))
	f.now = f.now.Add(5 * time.Minute)
	f.lifecycle(1, "subscriptionRemoved")
	f.gone = true
	f.poll()
	if f.gone || f.r.s.Subscription == "" {
		t.Error("no room for a removal by Microsoft")
	}
	// That one takes a place too, so the second use has to be over as well.
	second := first.Add(4*time.Hour + 10*time.Minute)
	named(second)
	f.now = second.Add(-time.Second)
	named(second)
	for _, at := range []time.Time{second, second.Add(13 * time.Minute)} {
		f.now = at
		if got, err := f.resubscribe(); err != nil || !got.Done {
			t.Errorf("when there is room: %+v, %v", got, err)
		}
	}
	// The next place is free seven minutes from now, and the ten are longer.
	f.now = f.now.Add(time.Second)
	named(second.Add(23 * time.Minute))
}

// Whoever comes back at the time that was named is let in, although the words
// name no fraction of a second. The sixth use waits for the ingress.
func TestTheNamedTimeIsNotTooEarly(t *testing.T) {
	f := setup(t)
	f.one = true
	for use := 1; use <= 7; use++ {
		f.now = f.now.Add(300 * time.Millisecond)
		got, err := f.resubscribe()
		must(t, err)
		if use > 1 {
			_, after, _ := strings.Cut(got.Reason, "again from ")
			word, _, _ := strings.Cut(after, " ")
			at, err := time.Parse(time.RFC3339, word)
			if got.Ended || err != nil || !at.After(f.now) {
				t.Fatalf("use %d straight after the last one: %+v", use, got)
			}
			f.now = at
			got, err = f.resubscribe()
			must(t, err)
		}
		if !got.Done {
			t.Fatalf("use %d at the time that was named: %+v", use, got)
		}
	}
}

// From the end of the old subscription on the status names none, also while
// the ingress or Microsoft keeps the box waiting for the new one, and when the
// box learns of the end by its renewal alone. A proof that was missing before
// does not hide it.
func TestTheStatusNamesNoEndedSubscription(t *testing.T) {
	const none = "has ended and there is no new one yet"
	const proof = "came without Microsoft's proof token"
	for name, tc := range map[string]struct{ dropped, silent bool }{
		"answered":              {},
		"after dropped notices": {dropped: true},
		"without an answer":     {silent: true},
		"both":                  {dropped: true, silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			if tc.dropped {
				f.now = f.now.Add(time.Minute)
				f.unproven(1, f.message("1"))
				f.poll()
			}
			if st := f.r.Status(); strings.Contains(st.NotHearing, none) || tc.dropped != strings.Contains(st.NotHearing, proof) {
				t.Fatalf("before: %q", st.NotHearing)
			}
			if tc.silent {
				f.gone, f.drop = true, end
			}
			var between []Status
			f.seen = func(event string) {
				if event == "GET /v1/addresses" || event == create {
					between = append(between, f.r.Status())
				}
			}
			got, err := f.resubscribe()
			must(t, err)
			if len(between) != 2 || got.Done == tc.silent {
				t.Fatalf("%d looks, %+v", len(between), got)
			}
			for _, st := range between {
				if !st.Expires.IsZero() || !strings.Contains(st.NotHearing, none) || tc.dropped != strings.Contains(st.NotHearing, proof) {
					t.Errorf("between the two: until %v, %q", st.Expires, st.NotHearing)
				}
			}
			if st := f.r.Status(); !st.Expires.Equal(f.now.Add(23*time.Hour)) || strings.Contains(st.NotHearing, none) || tc.dropped != strings.Contains(st.NotHearing, proof) {
				t.Errorf("afterwards: until %v, %q", st.Expires, st.NotHearing)
			}
		})
	}
}

// How a person tells that the proof is back, in the help of the command: the
// status hears again and the last notice is a new one. The lines alone do not
// tell it, because the history brings them too.
func TestTheStatusTellsAProvenNoticeFromTheHistory(t *testing.T) {
	f := setup(t)
	look := func(when string, hears bool, last time.Time) {
		t.Helper()
		st := f.r.Status()
		if hears != (st.NotHearing == "") || !hears && !strings.Contains(st.NotHearing, "came without Microsoft's proof token") || !st.LastNotice.Equal(last) {
			t.Errorf("%s: %q, last notice %v, want %v", when, st.NotHearing, st.LastNotice, last)
		}
	}
	f.now = f.now.Add(time.Minute)
	f.messages = append(f.messages, f.message("1"))
	f.unproven(1, f.messages[0])
	f.poll()
	under := f.now
	look("under the limit", false, under)
	f.now = f.now.Add(time.Minute)
	f.messages = append(f.messages, f.message("2")) // no notice of this one came
	if got, err := f.resubscribe(); err != nil || !got.Done || !slices.Equal(f.arrived(), numbers(2)) {
		t.Fatalf("%+v, %v, gc has %v", got, err, f.arrived())
	}
	look("with the lines from the history", false, under)
	f.now = f.now.Add(time.Minute)
	f.unproven(2, f.message("3"))
	f.poll()
	look("after a notice without the proof", false, f.now)
	f.now = f.now.Add(time.Minute)
	f.notice(3, f.message("4"), "created")
	f.poll()
	look("after a notice with the proof", true, f.now)
}

func TestResubscribeRefusesABoxThatCannotHear(t *testing.T) {
	f := setup(t)
	log := slog.New(slog.DiscardHandler)
	away := token.New(nil, token.Options{})
	for name, tc := range map[string]struct {
		r    *Reader
		want string
	}{
		"not signed in": {New(f.cfg, away, log), "not signed in"},
		"inbound off":   {New(config.Config{StateFile: f.cfg.StateFile}, f.src, log), "off"},
		"not enrolled":  {New(f.cfg, f.src, log), "not enrolled"},
	} {
		f.events = nil
		got := tc.r.Resubscribe(t.Context())
		if got.Done || got.Ended || !strings.Contains(got.Reason, tc.want) || len(f.events) != 0 {
			t.Errorf("%s: %+v, asked %v", name, got, f.events)
		}
	}
}

// The reader stops before it comes to the subscription, or cannot write down
// first what it is about to do. Microsoft is asked for nothing.
func TestResubscribeThatCannotBeginChangesNothing(t *testing.T) {
	for name, spoil := range map[string]func(*fixture){
		"another account":     func(f *fixture) { f.who = "somebody else"; f.restart() },
		"no word from Graph":  func(f *fixture) { f.fail = "GET /v1.0/me"; f.restart() },
		"a disk that is full": func(f *fixture) { f.r.sync = func(*os.File) error { return errors.New("full") } },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			spoil(f)
			f.events = nil
			got, _ := f.resubscribe()
			if got.Done || got.Ended || !strings.Contains(got.Reason, "nothing was changed") || f.count(end)+f.count(create)+f.count(renew) != 0 {
				t.Errorf("%+v, the box asked %v", got, f.events)
			}
		})
	}
}

// Microsoft gives no answer. The box finds out by itself whether the old
// subscription still stands.
func TestAnEndWithoutAnAnswerIsLookedInto(t *testing.T) {
	for name, gone := range map[string]bool{"it still stands": false, "it has ended": true} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			// The last renewal has failed, and its wait would last an hour.
			f.r.s.RenewalFailed, f.r.s.Retry = f.now, f.now.Add(time.Hour)
			f.one, f.gone, f.drop, f.events = true, gone, end, nil
			got, err := f.resubscribe()
			must(t, err)
			if got.Done || got.Ended || !strings.Contains(got.Reason, "did not answer") || strings.Contains(got.Reason, "nothing was changed") ||
				!strings.HasSuffix(got.Reason, "again in ten minutes") {
				t.Errorf("the answer is %+v", got)
			}
			made := 0
			if gone {
				made = 1
			}
			if f.count(renew) != 1 || f.count(create) != made || f.gone || f.r.s.Owed || f.r.s.Subscription != "sub" {
				t.Errorf("the box asked %v", f.events)
			}
		})
	}
}

// If the old one has ended after all, the fifth use fills the ingress. The
// words after a lost answer name both times, and both are right.
func TestALostAnswerOnTheFifthUseNamesBothLimits(t *testing.T) {
	for name, gone := range map[string]bool{"it still stands": false, "it has ended": true} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.one = true
			free := f.now.Add(4 * time.Hour)
			for use := 1; use <= 5; use++ {
				if use >= 4 {
					f.gone, f.drop = gone && use == 5, end
				}
				got, err := f.resubscribe()
				must(t, err)
				f.drop = ""
				if both := strings.Contains(got.Reason, "from "+free.Format(time.RFC3339)+" on"); got.Done != (use < 4) || both != (use == 5) {
					t.Errorf("use %d: %+v", use, got)
				}
				if use == 4 { // it stands, so this one has filled no place
					f.now = f.now.Add(10 * time.Minute)
					got, err = f.resubscribe()
					must(t, err)
					if !got.Done {
						t.Errorf("after the lost answer: %+v", got)
					}
				}
				f.now = f.now.Add(10 * time.Minute)
			}
			if got, _ := f.resubscribe(); got.Done == gone {
				t.Errorf("ten minutes later: %+v", got)
			}
			f.now = free
			if got, _ := f.resubscribe(); !got.Done {
				t.Errorf("at the later time: %+v", got)
			}
		})
	}
}

// The old one has ended and Microsoft does not give a new one yet. The
// service goes on alone.
func TestANewOneThatIsRefusedIsTriedAgain(t *testing.T) {
	f := setup(t)
	f.fail, f.failCode, f.events = create, 409, nil
	got, err := f.resubscribe()
	if err == nil || got.Done || !got.Ended || !strings.Contains(got.Reason, "HTTP 409") || strings.Contains(got.Reason, "nothing was changed") {
		t.Errorf("%+v, %v", got, err)
	}
	f.fail = ""
	f.now = f.now.Add(31 * time.Second)
	f.poll()
	if f.count(end) != 1 || f.count(create) != 2 || f.r.s.Subscription != "sub" {
		t.Errorf("the box asked %v", f.events)
	}
}

// The ingress is away, and Microsoft was not asked for a new one.
func TestAnIngressThatIsAwayIsNotCalledMicrosoft(t *testing.T) {
	f := setup(t)
	f.fail = "GET /v1/addresses"
	got, err := f.resubscribe()
	if err == nil || got.Done || !got.Ended || !strings.Contains(got.Reason, "ingress") {
		t.Errorf("%+v, %v", got, err)
	}
	f.fail = ""
	f.poll()
	if f.r.s.Subscription == "" {
		t.Error("no new subscription after the ingress was back")
	}
}

// A request that a busy reader has not taken up is void: it does not end a
// subscription minutes after its sender was told that nothing happened.
func TestABusyReaderDoesNothingLater(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.hang = "GET /v1/inbox"
		q.wake()
		q.pass(time.Second)
		if q.hung != 1 {
			t.Fatal("the reader is not busy")
		}
		if got := q.ask(9 * time.Second); got.Done || got.Ended || !strings.Contains(got.Reason, "nothing was changed") {
			t.Errorf("the answer is %+v", got)
		}
		q.hang = ""
		q.pass(10 * time.Minute)
		if q.count(end) != 0 {
			t.Error("the subscription was ended later")
		}
		if got := q.ask(time.Second); !got.Done {
			t.Errorf("at rest the answer is %+v", got)
		}
	})
}

// A request that was given up before the reader took it is void, also when the
// reader is at rest and would take it at once.
func TestARequestThatWasGivenUpIsNotTakenUp(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		gone, giveUp := context.WithCancel(context.Background())
		giveUp()
		for range 20 { // of two ways that are open Go takes either
			if got := q.askUntil(gone, time.Second); got.Done || got.Ended || !strings.Contains(got.Reason, "given up") {
				t.Errorf("the answer is %+v", got)
			}
		}
		if q.count(end) != 0 {
			t.Error("the subscription was ended")
		}
	})
}

// Dropped notices alone never end a subscription.
func TestNobodyResubscribesByItself(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		for range 26 {
			m := q.message(strconv.Itoa(q.lines + 1))
			q.lines++
			q.unproven(q.lines, m)
			q.wake()
			q.pass(time.Hour)
		}
		if q.r.s.Drops["token missing"] != 26 || q.count(end) != 0 || q.count(create) != 1 {
			t.Errorf("drops %v, %d ended, %d made", q.r.s.Drops, q.count(end), q.count(create))
		}
	})
}
