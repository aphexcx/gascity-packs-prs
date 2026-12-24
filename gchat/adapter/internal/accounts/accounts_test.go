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
	b.Wrote("", thread, time.Now(), b.Peers())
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
		if answers[0] == answers[1] {
			t.Fatalf("message %d: told by both or by none: %v", i, answers)
		}
		// An edit, a deletion and a repeated delivery ask again.
		if tell(t, first, "users/1", m) != answers[0] || tell(t, second, "users/2", m) != answers[1] {
			t.Fatalf("message %d: the answer changed", i)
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
				first.Wrote("", thread, time.Unix(100, 0), first.Peers())
				second.Wrote("", thread, time.Unix(200, 0), second.Peers())
				first.Wrote("", thread, time.Unix(150, 0), first.Peers()) // seen late, written before
			}
			m := Message{Name: message, Thread: thread, Tagged: tc.tagged}
			answer := make(chan bool, 1)
			go func() { answer <- tell(t, first, "users/1", m) }()
			select {
			case told := <-answer:
				if tc.wait || !told {
					t.Fatalf("answered at once: %v", told)
				}
			case <-time.After(300 * time.Millisecond):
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
	second.Wrote("", thread, now, second.Peers())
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
	first.Wrote(message, thread, time.Now(), first.Peers())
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
	first.Wrote("spaces/linked/messages/topic", "spaces/linked/threads/topic", time.Now(), first.Peers())
	if warned != 1 {
		t.Fatal("a write that the folder refused was not reported")
	}
	for _, name := range []string{"spaces/../threads/topic", "spaces/room/threads/..", "spaces/room/threads/a/../../../x", "spaces/" + outside + "/threads/topic"} {
		first.Wrote(name, name, time.Now(), first.Peers())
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
