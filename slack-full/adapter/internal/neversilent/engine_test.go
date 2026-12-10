package neversilent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	t                *testing.T
	now              time.Time
	opts             Options
	e                *Engine
	posts            []string
	mails            []Mail
	postErr, mailErr error
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, now: time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	f.opts = Options{Enabled: true, City: "example-city", Channel: "slack", Path: filepath.Join(dir, "state.json"), HealthFile: filepath.Join(dir, "health.json"), OperatorContext: "example-operator", Now: func() time.Time { return f.now },
		Post: func(_ context.Context, m Message, line string) error {
			f.posts = append(f.posts, m.Conversation+"|"+m.Thread+"|"+line)
			return f.postErr
		},
		Send: func(_ context.Context, m Mail) error { f.mails = append(f.mails, m); return f.mailErr },
	}
	f.restart()
	return f
}

func (f *fixture) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *fixture) restart() { f.t.Helper(); var err error; f.e, err = New(f.opts); f.check(err) }
func (f *fixture) track(id, conv string) {
	f.t.Helper()
	f.check(f.e.Track(Message{ID: id, Conversation: conv, Thread: "example-thread", Created: f.now}))
}
func (f *fixture) poll() { f.t.Helper(); f.check(f.e.Poll(context.Background())) }
func (f *fixture) health(state string) {
	f.t.Helper()
	f.check(os.WriteFile(f.opts.HealthFile, []byte(fmt.Sprintf(`{"state":%q,"since":%q,"checked_at":%q}`, state, f.now.Format(time.RFC3339), f.now.Format(time.RFC3339))), 0600))
}

func TestIsStoppedReadsOnlyActiveStops(t *testing.T) {
	f := setup(t)
	var absent *Engine
	if absent.IsStopped("example") || f.e.IsStopped("missing") {
		t.Fatal("nil or missing engine reported a stop")
	}
	f.track("example", "example-conversation")
	if f.e.IsStopped("example") {
		t.Fatal("new message reported a stop")
	}
	f.check(f.e.Stop("example", false))
	before, err := os.ReadFile(f.opts.Path)
	f.check(err)
	for i := 0; i < 3; i++ {
		if !f.e.IsStopped("example") {
			t.Fatal("uncertain stop was missed")
		}
	}
	after, err := os.ReadFile(f.opts.Path)
	f.check(err)
	if string(before) != string(after) {
		t.Fatal("read changed durable state")
	}
	f.restart()
	if !f.e.IsStopped("example") {
		t.Fatal("restart lost stop")
	}
	f.check(f.e.Result("example", "delivered", nil))
	if f.e.IsStopped("example") {
		t.Fatal("delivered message stayed stopped")
	}
	f.check(f.e.Stop("example", true))
	if !f.e.IsStopped("example") {
		t.Fatal("definite stop was missed")
	}
	f.check(f.e.Forget("example"))
	if f.e.IsStopped("example") {
		t.Fatal("withdrawn message reported a stop")
	}
	f.opts.Enabled = false
	f.restart()
	if f.e.IsStopped("example") {
		t.Fatal("disabled engine reported a stop")
	}
}

func TestEpisodesPersistAndAggregateByCause(t *testing.T) {
	f := setup(t)
	for i := 0; i < 12; i++ {
		id := fmt.Sprint("example-message-", i)
		f.track(id, fmt.Sprint("example-conversation-", i%4))
		f.check(f.e.Result(id, "failed", []string{"example-session"}))
	}
	f.now = f.now.Add(FailureWait)
	f.poll()
	if len(f.posts) != 4 || len(f.mails) != 1 {
		t.Fatalf("posts=%d mails=%d", len(f.posts), len(f.mails))
	}
	if !strings.Contains(f.mails[0].Body, "messages: 12") || !strings.Contains(f.mails[0].Body, "conversations: 4") {
		t.Fatal(f.mails[0].Body)
	}
	f.restart()
	f.poll()
	if len(f.posts) != 4 || len(f.mails) != 1 {
		t.Fatal("restart repeated notification")
	}
	for i := 0; i < 12; i++ {
		f.check(f.e.Result(fmt.Sprint("example-message-", i), "delivered", []string{"example-session"}))
	}
	f.now = f.now.Add(time.Second)
	f.poll()
	if len(f.mails) != 2 || !strings.HasSuffix(f.mails[1].Subject, " cleared") {
		t.Fatalf("mails=%+v", f.mails)
	}
	if f.e.Status().OwnerLinesSevenDays != 4 || len(f.e.Status().Outages) != 0 {
		t.Fatalf("status=%+v", f.e.Status())
	}
	for _, mail := range f.mails {
		t.Log(mail.Subject + "\n" + mail.Body)
	}
}

func TestPendingResetsFailureAndNeverMeansDown(t *testing.T) {
	for _, failure := range []string{"failed", "unreachable"} {
		t.Run(failure, func(t *testing.T) {
			f := setup(t)
			f.track("example-message", "example-conversation")
			f.check(f.e.Result("example-message", failure, nil))
			f.now = f.now.Add(2 * time.Minute)
			f.check(f.e.Result("example-message", "pending", nil))
			f.now = f.now.Add(10 * time.Minute)
			f.poll()
			if len(f.posts)+len(f.mails) != 0 {
				t.Fatal("pending called down")
			}
			f.check(f.e.Result("example-message", failure, nil))
			f.now = f.now.Add(2 * time.Minute)
			f.poll()
			if len(f.posts) != 0 {
				t.Fatal("streak not reset")
			}
			f.now = f.now.Add(time.Minute)
			f.poll()
			if len(f.posts) != 1 {
				t.Fatal("continuous failure not reported")
			}
		})
	}
}

func TestStoppedUnknownWaitsAndSessionActSuppressesOwnerLine(t *testing.T) {
	for _, acted := range []bool{false, true} {
		f := setup(t)
		f.track("example-message", "example-conversation")
		f.check(f.e.Result("example-message", "pending", []string{"example-session"}))
		f.check(f.e.Stop("example-message", false))
		f.poll()
		if len(f.posts) != 0 || len(f.mails) != 1 {
			t.Fatal("unknown stop must mail immediately, but wait to post")
		}
		f.now = f.now.Add(2 * time.Minute)
		if acted {
			f.check(f.e.Act("example-conversation", "example-thread", "example-session", f.now))
		}
		f.now = f.now.Add(time.Minute)
		f.poll()
		want := 1
		if acted {
			want = 0
		}
		if len(f.posts) != want {
			t.Fatalf("acted=%v posts=%d", acted, len(f.posts))
		}
	}
}

func TestHealthRequiresDeliveredAndNoSessionAct(t *testing.T) {
	expected := map[string]string{
		"no_seat":      "I can't answer yet because no Claude account is signed in for me. The team that runs me has been told.",
		"seat_at_cap":  "I've reached my usage limit for now and can't answer until it resets. The team that runs me has been told.",
		"session_down": "I can't read your message right now. The team that runs me has been told, and I'll answer as soon as I'm back.",
	}
	for _, state := range []string{"ok", "no_seat", "seat_at_cap", "session_down"} {
		for _, acted := range []bool{false, true} {
			t.Run(fmt.Sprint(state, "/", acted), func(t *testing.T) {
				f := setup(t)
				f.track("example-message", "example-conversation")
				f.check(f.e.Result("example-message", "delivered", []string{"example-session"}))
				f.now = f.now.Add(2 * time.Minute)
				if acted {
					f.check(f.e.Act("example-conversation", "example-thread", "example-session", f.now))
				}
				f.now = f.now.Add(time.Minute)
				f.health(state)
				f.poll()
				want := 1
				if state == "ok" || acted {
					want = 0
				}
				if len(f.posts) != want {
					t.Fatalf("posts=%v", f.posts)
				}
				if want == 1 {
					if f.posts[0] != "example-conversation|example-thread|"+expected[state] {
						t.Fatalf("unexpected owner line: %q", f.posts[0])
					}
					t.Log(expected[state])
				}
			})
		}
	}
}

func TestOwnerMarkPrecedesPostAndRefusalDoesNotBlockMail(t *testing.T) {
	f := setup(t)
	f.postErr = errors.New("refused")
	f.opts.Post = func(_ context.Context, _ Message, _ string) error {
		// A second reader sees the reservation even before the network post.
		e, err := New(f.opts)
		f.check(err)
		if len(e.state.Owners) != 1 {
			t.Fatal("owner post before durable mark")
		}
		f.posts = append(f.posts, "refused")
		return f.postErr
	}
	f.restart()
	f.track("example-message", "example-conversation")
	f.check(f.e.Stop("example-message", true))
	f.poll()
	f.restart()
	f.poll()
	if len(f.posts) != 1 || len(f.mails) != 1 || f.e.Status().OwnerLinesSevenDays != 0 {
		t.Fatalf("posts=%v mails=%v status=%+v", f.posts, f.mails, f.e.Status())
	}
}

func TestMailRetriesPersistAndDoNotRepeatSuccessfulSend(t *testing.T) {
	f := setup(t)
	f.mailErr = errors.New("refused")
	f.track("example-message", "example-conversation")
	f.check(f.e.Stop("example-message", true))
	f.poll()
	f.restart()
	f.poll()
	if len(f.mails) != 1 {
		t.Fatal("restart bypassed retry interval")
	}
	f.now = f.now.Add(time.Minute)
	f.mailErr = nil
	f.poll()
	f.restart()
	f.poll()
	if len(f.mails) != 2 || f.mails[0].Key != f.mails[1].Key {
		t.Fatal("mail marks or stable key broken")
	}
}

func TestLocalMailKeySurvivesUpgradeAndRestart(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			f := setup(t)
			const conversation = "example-conversation"
			msg := Message{ID: "example-message", Created: f.now, Conversation: conversation}
			mark := ownerMark{Message: msg, Posted: true, At: f.now, Line: DownLine}
			episode := fmt.Sprintf("%x", sha256.Sum256([]byte(msg.ID+msg.Created.Format(time.RFC3339Nano))))
			want := "slack-silent:" + episode
			if legacy {
				mark.LocalMail.Tried = f.now.Add(-MailRetry)
				want = "slack-owner-notice:" + episode
			}
			f.check(f.e.change(func(s *state) { s.Owners[conversation] = mark }))
			var keys []string
			f.opts.SendLocal = func(_ context.Context, _ Message, _, key string) error {
				keys = append(keys, key)
				return errors.New("mail refused")
			}
			for range 2 {
				f.restart()
				f.poll()
				f.now = f.now.Add(MailRetry)
			}
			if len(keys) != 2 || keys[0] != want || keys[1] != want {
				t.Fatalf("mail keys = %q, want %q twice", keys, want)
			}
		})
	}
}

func TestNoOperatorContextAndOff(t *testing.T) {
	f := setup(t)
	f.opts.OperatorContext = ""
	logs := 0
	f.opts.Log = func(string) { logs++ }
	f.restart()
	if logs != 0 {
		t.Fatal("missing context logged before an outage")
	}
	f.track("example-message", "example-conversation")
	f.check(f.e.Stop("example-message", true))
	f.poll()
	f.restart()
	f.poll()
	if logs != 1 {
		t.Fatalf("missing context logged %d times for one outage", logs)
	}
	if len(f.mails) != 0 {
		t.Fatal("operator mail without context")
	}
	f.opts.Enabled = false
	f.restart()
	f.track("example-second", "example-other")
	f.check(f.e.Stop("example-second", true))
	f.poll()
	if len(f.posts) != 1 {
		t.Fatal("disabled engine posted")
	}
}

func TestOperatorMailContainsNoCustomerCanaries(t *testing.T) {
	f := setup(t)
	f.track("CANARY_MESSAGE_ID", "CANARY_ROOM_NAME")
	f.check(f.e.Stop("CANARY_MESSAGE_ID", true))
	f.poll()
	for _, m := range f.mails {
		if strings.Contains(m.Body+m.Subject+m.Key, "CANARY") {
			t.Fatal("customer coordinates leaked")
		}
		t.Log(m.Subject + "\n" + m.Body)
	}
}

func TestOwnerLineNeverBecomesAReminder(t *testing.T) {
	f := setup(t)
	f.track("example-message", "example-conversation")
	f.check(f.e.Stop("example-message", true))
	f.poll()
	f.now = f.now.Add(7 * time.Hour)
	f.poll()
	if len(f.posts) != 1 {
		t.Fatalf("old message got a reminder: %d posts", len(f.posts))
	}
	f.track("example-new-message", "example-conversation")
	f.check(f.e.Stop("example-new-message", true))
	f.poll()
	if len(f.posts) != 2 {
		t.Fatal("new message after cooldown did not get a line")
	}
}

func TestFakeGCBinaryRecordsRemoteMailArguments(t *testing.T) {
	f := setup(t)
	argsPath := filepath.Join(t.TempDir(), "args.txt")
	bin := filepath.Join(t.TempDir(), "fake-gc")
	t.Setenv("NEVER_SILENT_TEST_ARGS", argsPath)
	f.check(os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$NEVER_SILENT_TEST_ARGS\"\n"), 0700))
	f.opts.GC = bin
	f.opts.Send = nil
	f.restart()
	f.track("CANARY_MESSAGE", "CANARY_CONVERSATION")
	f.check(f.e.Stop("CANARY_MESSAGE", true))
	f.poll()
	args, err := os.ReadFile(argsPath)
	f.check(err)
	if !strings.Contains(string(args), "mail\nsend\n--context\nexample-operator\nmayor\n--dedup\nnever-silent:") || strings.Contains(string(args), "CANARY") {
		t.Fatal(string(args))
	}
	t.Log(string(args))
}

func TestUnackedDeliveryOutageMailAndOwnerCooldown(t *testing.T) {
	f := setup(t)
	overdue := true
	f.opts.UnackedOverdue = func(now time.Time) (*AckedDeliveryStatus, []Message) {
		if !overdue {
			return &AckedDeliveryStatus{State: "ok", CheckedAt: now, BoundSeconds: 180, UnackedCount: 0, OverdueCount: 0}, nil
		}
		return &AckedDeliveryStatus{
				State: "unacked_overdue", Since: f.now, CheckedAt: now, BoundSeconds: 180,
				UnackedCount: 1, OverdueCount: 1, OldestUnackedAt: f.now.Add(-4 * time.Minute),
				OldestAgeSeconds: 240, Channels: []string{"D0EXAMPLE1"}, Reason: "overdue",
			}, []Message{{
				ID: "acked:ad-001", Conversation: "D0EXAMPLE1", Thread: "100.1",
				Created: f.now.Add(-4 * time.Minute), Targets: []string{"session-example"},
			}}
	}
	f.restart()
	f.poll()
	if len(f.posts) != 1 || len(f.mails) != 1 {
		t.Fatalf("posts=%d mails=%d want 1/1", len(f.posts), len(f.mails))
	}
	if !strings.Contains(f.mails[0].Subject, "unacked_delivery") || strings.Contains(f.mails[0].Subject, "cleared") {
		t.Fatalf("unexpected open mail subject: %q", f.mails[0].Subject)
	}
	st := f.e.Status()
	if st.AckedDelivery == nil || st.AckedDelivery.State != "unacked_overdue" || st.AckedDelivery.OverdueCount != 1 {
		t.Fatalf("unexpected AckedDelivery status: %+v", st.AckedDelivery)
	}
	// Repeat poll inside OwnerCooldown must not send duplicate owner notice or mail.
	f.now = f.now.Add(10 * time.Minute)
	f.poll()
	if len(f.posts) != 1 || len(f.mails) != 1 {
		t.Fatalf("duplicate notice/mail within cooldown: posts=%d mails=%d", len(f.posts), len(f.mails))
	}
	// Clear overdue -> :cleared mail fires.
	overdue = false
	f.now = f.now.Add(time.Minute)
	f.poll()
	if len(f.mails) != 2 || !strings.HasSuffix(f.mails[1].Subject, "unacked_delivery cleared") || !strings.HasSuffix(f.mails[1].Key, ":cleared") {
		t.Fatalf("expected cleared mail, got %+v", f.mails)
	}
}
