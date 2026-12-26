package accounts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	message = "spaces/room/messages/one.two"
	thread  = "spaces/room/threads/topic"
)

func account(name, user string) Account {
	return Account{Name: name, UserID: user, Subscription: "projects/p/subscriptions/" + name, Spaces: []string{"spaces/room"}}
}

// two is a city with both services announced.
func two(t *testing.T) (first, second *Book) {
	t.Helper()
	city := t.TempDir()
	first, second = Open(city, DefaultService, nil), Open(city, "gchat-2", nil)
	for _, step := range []error{second.Announce(account("two", "users/2")), first.Announce(account("one", "users/1")), second.Announce(account("two", "users/2"))} {
		if step != nil {
			t.Fatal(step)
		}
	}
	return first, second
}

func tell(t *testing.T, b *Book, self string, m Message) bool {
	t.Helper()
	told, err := b.Tell(t.Context(), m, self, b.Peers())
	if err != nil {
		t.Fatal(err)
	}
	return told
}

func TestACityWithOneAccountHasNoFolder(t *testing.T) {
	city := t.TempDir()
	b := Open(city, DefaultService, nil)
	if err := b.Announce(account("one", "users/1")); err != nil {
		t.Fatal(err)
	}
	b.Wrote("", thread, time.Now())
	if !tell(t, b, "users/1", Message{Name: message, Thread: thread}) {
		t.Fatal("the only account did not tell its message")
	}
	if left, _ := os.ReadDir(city); len(left) != 0 {
		t.Fatalf("a city with one account got %v", left)
	}
	var none *Book
	if told, err := none.Tell(t.Context(), Message{Name: message}, "users/1", none.Peers()); !told || err != nil {
		t.Fatal("no book must mean: told")
	}
}

func TestAMessageBothSeeIsToldOnceForGood(t *testing.T) {
	first, second := two(t)
	for i := range 40 {
		m := Message{Name: fmt.Sprintf("spaces/room/messages/m%d", i)}
		answers := make([]bool, 2)
		var both sync.WaitGroup
		both.Go(func() { answers[0], _ = first.Tell(context.Background(), m, "users/1", first.Peers()) })
		both.Go(func() { answers[1], _ = second.Tell(context.Background(), m, "users/2", second.Peers()) })
		both.Wait()
		if !answers[0] || answers[1] {
			t.Fatalf("message %d: not told by the first account alone: %v", i, answers)
		}
		// An edit, a deletion and a repeated delivery ask again.
		if tell(t, first, "users/1", m) != answers[0] || tell(t, second, "users/2", m) != answers[1] {
			t.Fatalf("message %d: the answer changed", i)
		}
	}
}

// Every process that asks at the same moment must hear the same name.
func TestARaceForAMessageHasOneWinner(t *testing.T) {
	city := t.TempDir()
	if err := Open(city, "gchat-2", nil).Announce(account("two", "users/2")); err != nil {
		t.Fatal(err)
	}
	const racers = 8
	for i := range 60 {
		var ready, done sync.WaitGroup
		start := make(chan struct{})
		heard := make([]string, racers)
		for n := range racers {
			ready.Add(1)
			done.Go(func() {
				b := Open(city, fmt.Sprintf("service-%d", n), nil)
				ready.Done()
				<-start
				holds, err := b.claim(fmt.Sprintf("told/room/m%d", i), b.service)
				if err != nil {
					t.Error(err)
				}
				heard[n] = holds
			})
		}
		ready.Wait()
		close(start)
		done.Wait()
		for _, name := range heard {
			if name == "" || name != heard[0] {
				t.Fatalf("message %d: they heard %q", i, heard)
			}
		}
	}
}

func TestTheAccountItIsMeantForTellsIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tagged []string
		spoke  bool // the second account wrote in the thread last
		wait   bool // the first service waits for the second
	}{
		{"the other is tagged", []string{"users/9", "users/2"}, false, true},
		{"an answer in the other's thread", nil, true, true},
		{"this one is tagged in the other's thread", []string{"users/1"}, true, false},
		{"both are tagged", []string{"users/1", "users/2"}, false, false},
		{"nobody is", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first, second := two(t)
			if tc.spoke {
				first.Wrote("", thread, time.Unix(100, 0))
				second.Wrote("", thread, time.Unix(200, 0))
				first.Wrote("", thread, time.Unix(150, 0)) // seen late, written before
			}
			m := Message{Name: message, Thread: thread, Tagged: tc.tagged}
			answer := make(chan bool, 1)
			go func() { answer <- tell(t, first, "users/1", m) }()
			// On a busy machine an answer at once is not quick, but it comes
			// before the end of a wait.
			patience := yieldFor - 500*time.Millisecond
			if tc.wait {
				patience = 300 * time.Millisecond
			}
			select {
			case told := <-answer:
				if tc.wait || !told {
					t.Fatalf("answered at once: %v", told)
				}
			case <-time.After(patience):
				if !tc.wait {
					t.Fatal("it waits for nobody's sake")
				}
				if !tell(t, second, "users/2", m) {
					t.Fatal("the account it is meant for does not tell it")
				}
				if <-answer {
					t.Fatal("told twice")
				}
			}
		})
	}
}

func TestALineIsLeftToTheOneAccountItTagsWhileThatOneHears(t *testing.T) {
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	here := []string{"spaces/room"}
	for _, tc := range []struct {
		name   string
		tagged []string
		other  Account
		told   bool
		left   bool
	}{
		{"it hears", []string{"users/2"}, Account{UserID: "users/2", Heard: ago(0), Spaces: here}, false, true},
		{"it is at work on one line for a minute and a half", []string{"users/2"}, Account{UserID: "users/2", Heard: ago(90 * time.Second), Spaces: here}, false, true},
		{"it hangs, or is signed out, for more than two minutes", []string{"users/2"}, Account{UserID: "users/2", Heard: ago(stale + time.Second), Spaces: here}, false, false},
		{"it had nothing in hand for an hour", []string{"users/2"}, Account{UserID: "users/2", Heard: ago(0), Free: ago(time.Hour), Spaces: here}, false, true},
		{"its adapter says nothing of it", []string{"users/2"}, Account{UserID: "users/2", Spaces: here}, false, false},
		{"it is not in the room", []string{"users/2"}, Account{UserID: "users/2", Heard: ago(0), Spaces: []string{"spaces/other"}}, false, false},
		{"it waits for the first one", []string{"users/2"}, Account{UserID: "users/2", Heard: ago(0), Spaces: here, Idle: Waiting}, false, false},
		{"the line is told already", []string{"users/2"}, Account{UserID: "users/2", Heard: ago(0), Spaces: here}, true, false},
		{"the line tags both", []string{"users/1", "users/2"}, Account{UserID: "users/2", Heard: ago(0), Spaces: here}, false, false},
		{"the line tags nobody", nil, Account{UserID: "users/2", Heard: ago(0), Spaces: here}, false, false},
		{"a tag without a user, and an account that does not know its own", []string{""}, Account{Heard: ago(0), Spaces: here}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := two(t)
			tc.other.Service, tc.other.Name, tc.other.Subscription = "gchat-2", "two", "projects/p/subscriptions/two"
			if err := second.announce(tc.other); err != nil {
				t.Fatal(err)
			}
			m := Message{Name: message, Tagged: tc.tagged}
			if tc.told && !second.Take(message) {
				t.Fatal("not claimed")
			}
			want := map[bool]string{true: "gchat-2"}[tc.left]
			if got := first.LeavesTo(m, "users/1", first.Peers()); got != want {
				t.Fatalf("left to %q, want %q", got, want)
			}
		})
	}
}

func TestWhatBecameOfALineThatWasLeft(t *testing.T) {
	start := time.Now()
	at := func(d time.Duration) time.Time { return start.Add(d) }
	for _, tc := range []struct {
		name        string
		now         time.Duration // the line was left at 0
		heard, free time.Duration // of the account it was left to; 0 is not said
		taker       string
		told, waits bool
	}{
		{"it is at work", time.Hour, time.Hour - time.Minute, 0, "", false, true},
		{"it had nothing in hand long before, and the line is new", time.Minute, time.Minute, -time.Hour, "", false, true},
		{"it had nothing in hand for two minutes since", stale + time.Second, stale + time.Second, -time.Hour, "", false, false},
		{"it was free for a moment and is at work again", 5 * time.Minute, 5 * time.Minute, 0, "", false, true},
		{"it is free since a minute, after a long queue", 5 * time.Minute, 5 * time.Minute, 4 * time.Minute, "", false, true},
		{"it is free for two minutes, after a long queue", 5 * time.Minute, 5 * time.Minute, 3*time.Minute - time.Second, "", false, false},
		{"it hangs, or is signed out", 5 * time.Minute, 3*time.Minute - time.Second, 0, "", false, false},
		{"it told the line", time.Second, time.Second, 0, "gchat-2", true, false},
		{"this one claimed it and was stopped before it told it", time.Second, time.Second, 0, "gchat", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := two(t)
			a := account("two", "users/2")
			a.Service, a.Heard = "gchat-2", at(tc.heard)
			if tc.free != 0 {
				a.Free = at(tc.free)
			}
			if err := second.announce(a); err != nil {
				t.Fatal(err)
			}
			if tc.taker != "" {
				taker := map[string]*Book{"gchat": first, "gchat-2": second}[tc.taker]
				if !taker.Take(message) {
					t.Fatal("not claimed")
				}
			}
			first.now = func() time.Time { return at(tc.now) }
			if told, waits := first.Left(message, "gchat-2", start); told != tc.told || waits != tc.waits {
				t.Fatalf("told %v, waits %v; want %v, %v", told, waits, tc.told, tc.waits)
			}
		})
	}
	first, _ := two(t)
	if told, waits := first.Left(message, "gchat-3", start); told || waits {
		t.Fatalf("a service that is gone: told %v, waits %v", told, waits)
	}
}

// The other one wakes in the second in which its line is taken back.
func TestALineTakenBackHasOneTeller(t *testing.T) {
	first, second := two(t)
	for i := range 40 {
		m := Message{Name: fmt.Sprintf("spaces/room/messages/m%d", i), Tagged: []string{"users/2"}}
		var both sync.WaitGroup
		var took, told bool
		both.Go(func() { took = first.Take(m.Name) })
		both.Go(func() { told, _ = second.Tell(context.Background(), m, "users/2", second.Peers()) })
		both.Wait()
		if took == told {
			t.Fatalf("message %d: taken back %v, told %v", i, took, told)
		}
	}
}

// A message for nobody, seen by the second account first.
func TestTheSecondAccountLeavesAnOpenMessageToTheFirst(t *testing.T) {
	open := Message{Name: message, Thread: thread}
	for _, tc := range []struct {
		name    string
		prepare func(first, second *Book, m *Message)
		answers time.Duration // when the first account asks; 0: never
		told    bool          // by the second
		atOnce  bool
	}{
		{"the first is in time", nil, 500 * time.Millisecond, false, false},
		{"both are tagged", func(_, _ *Book, m *Message) { m.Tagged = []string{"users/1", "users/2"} }, 500 * time.Millisecond, false, false},
		{"the first is too slow", nil, yieldFor + time.Second, true, false},
		{"the first is down", nil, 0, true, false},
		{"the second wrote in the thread last", func(_, second *Book, _ *Message) {
			second.Wrote("", thread, time.Unix(200, 0))
		}, 0, true, true},
		{"the first is not in the room", func(first, _ *Book, _ *Message) {
			a := account("one", "users/1")
			a.Spaces = []string{"spaces/another"}
			if err := first.Announce(a); err != nil {
				t.Error(err)
			}
		}, 0, true, true},
		{"both are tagged where the first hears only tags", func(first, _ *Book, m *Message) {
			m.Tagged = []string{"users/1", "users/2"}
			a := account("one", "users/1")
			a.Mentions = []string{"spaces/room"}
			if err := first.Announce(a); err != nil {
				t.Error(err)
			}
		}, 500 * time.Millisecond, false, false},
		{"the first is tagged in a room it has not listed yet", func(first, _ *Book, m *Message) {
			m.Tagged = []string{"users/1"}
			a := account("one", "users/1")
			a.Spaces = nil
			if err := first.Announce(a); err != nil {
				t.Error(err)
			}
		}, 500 * time.Millisecond, false, false},
		{"the first hears only tags there", func(first, _ *Book, _ *Message) {
			a := account("one", "users/1")
			a.Mentions = []string{"spaces/room"}
			if err := first.Announce(a); err != nil {
				t.Error(err)
			}
		}, 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first, second := two(t)
			m := open
			if tc.prepare != nil {
				tc.prepare(first, second, &m)
			}
			late := make(chan bool, 1)
			if tc.answers != 0 {
				go func() {
					time.Sleep(tc.answers)
					late <- tell(t, first, "users/1", m)
				}()
			}
			start := time.Now()
			if told := tell(t, second, "users/2", m); told != tc.told {
				t.Fatalf("the second account tells it: %v", told)
			}
			if waited := time.Since(start); tc.atOnce != (waited < 400*time.Millisecond) {
				t.Fatalf("it waited %s", waited)
			}
			if tc.answers != 0 && <-late == tc.told {
				t.Fatal("told twice, or by nobody")
			}
		})
	}
}

func TestASlowMomentDoesNotEndTheWaiting(t *testing.T) {
	t.Parallel()
	first, second := two(t)
	next := func(i int) Message { return Message{Name: fmt.Sprintf("spaces/room/messages/n%d", i)} }
	if !tell(t, second, "users/2", next(1)) {
		t.Fatal("nobody told the message the first account was too slow for")
	}
	tell(t, first, "users/1", next(2)) // it is back
	if tell(t, second, "users/2", next(2)) {
		t.Fatal("told twice")
	}
	done := make(chan bool, 1)
	go func() { done <- tell(t, second, "users/2", next(3)) }()
	time.Sleep(300 * time.Millisecond)
	if !tell(t, first, "users/1", next(3)) || <-done {
		t.Fatal("the second account did not wait again")
	}
}

func TestAMessageIsNotLostWhenTheOtherAccountIsDown(t *testing.T) {
	m := func(i int) Message {
		return Message{Name: fmt.Sprintf("spaces/room/messages/m%d", i), Tagged: []string{"users/2"}}
	}
	t.Run("running but deaf", func(t *testing.T) {
		t.Parallel()
		first, second := two(t)
		start := time.Now()
		if !tell(t, first, "users/1", m(1)) {
			t.Fatal("nobody told it")
		}
		if waited := time.Since(start); waited < yieldFor {
			t.Fatalf("waited only %s", waited)
		}
		start = time.Now()
		if !tell(t, first, "users/1", m(2)) || time.Since(start) > yieldFor/2 {
			t.Fatal("every message waits for an account that does not answer")
		}
		if tell(t, second, "users/2", m(1)) {
			t.Fatal("told again when the other came back")
		}
	})
	t.Run("not running", func(t *testing.T) {
		t.Parallel()
		first, second := two(t)
		old := time.Now().Add(-2 * stale)
		if err := os.Chtimes(filepath.Join(second.dir, "gchat-2.json"), old, old); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if !tell(t, first, "users/1", m(1)) || time.Since(start) > yieldFor/2 {
			t.Fatal("waited for a service that is not running")
		}
	})
	t.Run("taken out of the city", func(t *testing.T) {
		t.Parallel()
		first, second := two(t)
		if !tell(t, second, "users/2", m(1)) {
			t.Fatal("not told")
		}
		if err := os.Remove(filepath.Join(second.dir, "gchat-2.json")); err != nil {
			t.Fatal(err)
		}
		if !tell(t, first, "users/1", m(1)) {
			t.Fatal("an edit of a message the removed account told reaches nobody")
		}
	})
	t.Run("the first one taken out", func(t *testing.T) {
		t.Parallel()
		first, second := two(t)
		if !tell(t, first, "users/1", m(1)) || tell(t, second, "users/2", m(1)) {
			t.Fatal("the first did not tell it alone")
		}
		if err := os.Remove(filepath.Join(first.dir, "gchat.json")); err != nil {
			t.Fatal(err)
		}
		if !tell(t, second, "users/2", m(1)) {
			t.Fatal("an edit of a message the removed account told reaches nobody")
		}
	})
	t.Run("the folder cannot be written", func(t *testing.T) {
		t.Parallel()
		first, _ := two(t)
		warned := ""
		first.warn = func(s string) { warned = s }
		if err := os.WriteFile(filepath.Join(first.dir, "told"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if !tell(t, first, "users/1", m(1)) || warned == "" {
			t.Fatal("a broken folder cost a message, or nobody heard of it")
		}
	})
	t.Run("a stop while it waits", func(t *testing.T) {
		t.Parallel()
		first, _ := two(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := first.Tell(ctx, m(1), "users/1", first.Peers()); !errors.Is(err, context.Canceled) {
			t.Fatalf("a stopped wait settled the message: %v", err)
		}
	})
}

func TestTwoServicesCannotShareWhatEachNeeds(t *testing.T) {
	for want, change := range map[string]func(*Account){
		"account name":   func(a *Account) { a.Name = "one" },
		"subscription":   func(a *Account) { a.Subscription = "projects/p/subscriptions/one" },
		"same Google":    func(a *Account) { a.UserID = "users/1" },
		"letters, digit": func(a *Account) { a.Name = "two words" },
	} {
		_, second := two(t)
		a := account("two", "users/2")
		change(&a)
		err := second.Announce(a)
		var setting *SettingError
		if !errors.As(err, &setting) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

func TestOnlyPrivateFilesAndOldOnesGo(t *testing.T) {
	first, second := two(t)
	now := time.Now()
	for i, age := range []time.Duration{0, keep - time.Hour, keep + time.Hour} {
		name := fmt.Sprintf("spaces/room/messages/m%d", i)
		tell(t, first, "users/1", Message{Name: name})
		at := now.Add(-age)
		if err := os.Chtimes(filepath.Join(first.dir, "told/room", fmt.Sprintf("m%d", i)), at, at); err != nil {
			t.Fatal(err)
		}
	}
	first.now = func() time.Time { return now.Add(25 * time.Hour) }
	second.Wrote("", thread, now)
	var files []string
	announce := func() {
		if err := first.Announce(account("one", "users/1")); err != nil {
			t.Fatal(err)
		}
	}
	announce()
	err := filepath.Walk(first.dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %s", path, info.Mode())
		}
		if !info.IsDir() {
			rel, _ := filepath.Rel(first.dir, path)
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"gchat-2.json", "gchat.json", "spoke/room/topic", "told/room/m0"}; !slices.Equal(files, want) {
		t.Fatalf("files %v, want %v", files, want)
	}
}

func TestANameThatIsNoFileNameIsToldAndNotWritten(t *testing.T) {
	first, _ := two(t)
	for _, name := range []string{"spaces/room/messages/..", "spaces/../messages/a", "spaces/room/messages/a/b", "spaces/room/messages/.new-1", ""} {
		if !tell(t, first, "users/1", Message{Name: name}) {
			t.Errorf("%q was not told", name)
		}
	}
	if _, err := os.Stat(filepath.Join(first.dir, "told")); !os.IsNotExist(err) {
		t.Fatal("something was written for them")
	}
}

func TestAnAccountsOwnPostIsItsOwnToAnswerBy(t *testing.T) {
	first, second := two(t)
	first.Wrote(message, thread, time.Now())
	if got := first.read("told/room/one.two"); got != "gchat" {
		t.Fatalf("the post is held for %q", got)
	}
	if tell(t, second, "users/2", Message{Name: message}) {
		t.Fatal("the other account tells it")
	}
}

func TestNoNameAndNoLinkLeadsOutOfTheFolder(t *testing.T) {
	first, _ := two(t)
	old := time.Now().Add(-2 * keep)
	outside := t.TempDir()
	victim := filepath.Join(outside, "topic")
	if err := os.WriteFile(victim, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(victim, old, old); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"told", "spoke"} {
		if err := os.MkdirAll(filepath.Join(first.dir, kind), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(first.dir, kind, "linked")); err != nil {
			t.Fatal(err)
		}
	}
	warned := 0
	first.warn = func(string) { warned++ }
	first.Wrote("spaces/linked/messages/topic", "spaces/linked/threads/topic", time.Now())
	if warned != 1 {
		t.Fatal("a write that the folder refused was not reported")
	}
	for _, name := range []string{"spaces/../threads/topic", "spaces/room/threads/..", "spaces/room/threads/a/../../../x", "spaces/" + outside + "/threads/topic"} {
		first.Wrote(name, name, time.Now())
	}
	first.prune(time.Now().Add(-keep))
	info, err := os.Stat(victim)
	if err != nil {
		t.Fatalf("a file outside the folder was removed: %v", err)
	}
	if data, _ := os.ReadFile(victim); string(data) != "theirs" || !info.ModTime().Equal(old.Truncate(time.Nanosecond)) && info.ModTime().After(old.Add(time.Second)) {
		t.Fatalf("a file outside the folder was written: %q", data)
	}
	if left, _ := os.ReadDir(outside); len(left) != 1 {
		t.Fatalf("something was written outside: %v", left)
	}
	if left, _ := os.ReadDir(filepath.Join(first.dir, "spoke")); len(left) != 1 {
		t.Fatalf("a refused name left something: %v", left)
	}
}

// A refused service is no account of the city: nobody counts it, and the first
// one goes on writing down what it tells, for the day the second one is right.
func TestARefusedServiceIsNoAccountAndMissesNothing(t *testing.T) {
	for name, stop := range map[string]func(*Book) error{
		"a setting both have": func(b *Book) error { return b.Announce(account("one", "users/2")) },
		"it ended by itself":  func(b *Book) error { b.Stopped(); return errors.New("ended") },
	} {
		t.Run(name, func(t *testing.T) {
			first, second := two(t)
			if err := stop(second); err == nil {
				t.Fatal("it was not refused")
			}
			if left := first.Peers(); len(left) != 1 || left[0].Idle != stopped {
				t.Fatalf("the first service still counts %+v", left)
			}
			if err := first.Announce(account("one", "users/1")); err != nil {
				t.Fatalf("the first one minds it: %v", err)
			}
			if !tell(t, first, "users/1", Message{Name: message}) {
				t.Fatal("the first did not tell its message")
			}
			if err := second.Announce(account("two", "users/2")); err != nil {
				t.Fatal(err)
			}
			if tell(t, second, "users/2", Message{Name: message}) {
				t.Fatal("the corrected second service told it again")
			}
			if back := first.Peers(); len(back) != 1 || !back[0].Runs() {
				t.Fatal("the corrected service does not count")
			}
		})
	}
}

func TestAServiceThatStillWaitsIsNotWaitedFor(t *testing.T) {
	first, second := two(t)
	waiting := account("two", "users/2")
	waiting.Idle = Waiting
	if err := second.Announce(waiting); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if !tell(t, first, "users/1", Message{Name: message, Tagged: []string{"users/2"}}) || time.Since(began) > yieldFor/2 {
		t.Fatalf("the first waited %s for a service that does not run yet", time.Since(began))
	}
}

// The first service comes back and writes down its past: it is not ready, and
// still it is not a service that is gone, whose messages the other takes over.
func TestAFirstServiceThatIsNotReadyKeepsItsMessages(t *testing.T) {
	first, second := two(t)
	self := account("one", "users/1")
	self.Idle = Waiting
	if err := first.Announce(self); err != nil {
		t.Fatal(err)
	}
	first.Wrote(message, "", time.Time{})
	if peers := second.Peers(); len(peers) != 1 || peers[0].Runs() {
		t.Fatalf("it counts as ready: %+v", peers)
	}
	if tell(t, second, "users/2", Message{Name: message}) {
		t.Fatal("told twice")
	}
}

// A stopped service still belongs to the city: what it told stays with it. An
// edit waits until it is back, and nothing is told twice meanwhile.
func TestAStoppedServiceKeepsWhatItTold(t *testing.T) {
	first, second := two(t)
	m := Message{Name: message, Tagged: []string{"users/2"}}
	if !tell(t, second, "users/2", m) {
		t.Fatal("wrong fixture")
	}
	second.Stopped()
	if tell(t, first, "users/1", m) {
		t.Fatal("the first tells it again")
	}
	if err := second.Announce(account("two", "users/2")); err != nil {
		t.Fatal(err)
	}
	if !tell(t, second, "users/2", m) || tell(t, first, "users/1", m) {
		t.Fatal("back again, it does not tell the edit")
	}
}

// It can fail at its start, before it has said anything in this run.
func TestAServiceThatFailsBeforeItSpeaksIsStoppedToo(t *testing.T) {
	first, second := two(t)
	(&Book{dir: second.dir, service: "gchat-2", now: time.Now, warn: func(string) {}, silent: map[string]time.Time{}}).Stopped()
	if peers := first.Peers(); len(peers) != 1 || peers[0].Idle != stopped || peers[0].UserID != "users/2" {
		t.Fatalf("the folder says %+v", peers)
	}
}

// What the stopped service's user wrote is still the city's own.
func TestAStoppedServicesUserStaysOurs(t *testing.T) {
	first, second := two(t)
	second.Stopped()
	if !Ours(first.Peers(), "users/2") {
		t.Fatal("its late post would be told as a stranger's")
	}
	// Refused because it is signed in as the first one's user, and tried again
	// before it knows its user, it is still the user it was.
	if err := second.Announce(account("two", "users/1")); err == nil {
		t.Fatal("it was not refused")
	}
	if err := second.Announce(account("two", "")); err != nil {
		t.Fatal(err)
	}
	if peers := first.Peers(); Ours(peers, "users/1") || !Ours(peers, "users/2") {
		t.Fatalf("the folder says %+v", peers)
	}
}
