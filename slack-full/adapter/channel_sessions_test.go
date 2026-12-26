package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// twoSessionRoom is gc for a channel with the sessions s1 and s2. Each has the
// lines that has names; a post to the channel runs out of time.
func twoSessionRoom(t *testing.T, has func(session string) map[string]string) config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		session, ok := strings.CutSuffix(req.URL.Path, "/transcript")
		if !ok {
			http.Error(w, "too slow", http.StatusGatewayTimeout)
			return
		}
		session = path.Base(session)
		messages := []any{}
		for ts, text := range has(session) {
			written, _ := lineWrittenAt(ts)
			messages = append(messages, fakeUserEntry("conversation-"+session, "u-"+ts, written.Add(5*time.Second), fakeExtmsgReminder("C1", "Example", text, ts, "")))
		}
		json.NewEncoder(w).Encode(map[string]any{"id": session, "format": "raw", "messages": messages})
	}))
	t.Cleanup(srv.Close)
	return recoveryTestConfig(t, srv.URL)
}

func observeOnce(t *testing.T, cfg config, now time.Time) {
	t.Helper()
	o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now }}
	o.fetch = o.fetchTranscript
	o.notify = func(context.Context, []inboundJournalRecord) error { return nil }
	if err := o.step(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The sessions of a channel are all those its last delivery was for, also one
// that missed it. The ingestion observer writes a row of its own for each
// session, an older delivery can be concluded after a newer one, and a restart
// reads every row again. None of that may shorten the list: one session's copy
// would hide another one's loss (gp-57rt3).
func TestAChannelKeepsAllItsSessions(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second)
	older, newer := slackTSFromTime(start.Add(-2*time.Minute)), slackTSFromTime(start.Add(-time.Minute))
	type delivery struct{ ts, phase, status, s1, s2 string }
	both := []string{"s1", "s2"}
	for _, tc := range []struct {
		name       string
		deliveries []delivery
		want       []string
	}{
		{"both got it", []delivery{{older, "accepted", "delivered", "delivered", "delivered"}}, both},
		{"one missed it", []delivery{{older, "accepted", "partial", "failed", "delivered"}}, both},
		{"one has left", []delivery{{older, "accepted", "delivered", "delivered", "delivered"}, {newer, "accepted", "delivered", "", "delivered"}}, []string{"s2"}},
		{"a held line is concluded", []delivery{{older, "accepted", "pending", "", ""}, {older, "concluded", "delivered", "delivered", "delivered"}}, both},
		{"an older line is concluded after a newer one", []delivery{{older, "accepted", "pending", "", "pending"}, {newer, "accepted", "delivered", "delivered", "delivered"}, {older, "concluded", "delivered", "", "delivered"}}, both},
		{"an older line is posted after a newer one", []delivery{{newer, "accepted", "delivered", "", "delivered"}, {older, "accepted", "delivered", "delivered", "delivered"}}, both},
		// gc's quick answer names only the sessions it has resolved so far.
		{"an unfinished answer names one", []delivery{{older, "accepted", "delivered", "delivered", "delivered"}, {newer, "accepted", "pending", "", "pending"}}, both},
		// A conclusion is finished, also one that says pending: gc says so of a
		// room when one copy landed or may have, and not all did.
		{"a conclusion that says pending", []delivery{{newer, "accepted", "pending", "", "pending"}, {newer, "concluded", "pending", "failed", "delivered"}}, both},
		{"one has left, by a conclusion that says pending", []delivery{{older, "accepted", "delivered", "delivered", "delivered"}, {newer, "accepted", "pending", "", ""}, {newer, "concluded", "pending", "", "pending"}}, []string{"s2"}},
		{"only unfinished answers", []delivery{{older, "accepted", "pending", "pending", ""}, {newer, "accepted", "pending", "", "pending"}}, nil},
		{"an unfinished answer names one that joined", []delivery{{older, "accepted", "delivered", "delivered", ""}, {newer, "accepted", "pending", "", "pending"}}, both},
		{"one that an unfinished answer named has left", []delivery{{newer, "accepted", "pending", "pending", "pending"}, {newer, "concluded", "delivered", "", "delivered"}}, []string{"s2"}},
		{"one named for an older line, then for a newer one", []delivery{{older, "accepted", "pending", "pending", ""}, {newer, "accepted", "pending", "pending", ""}, {older, "concluded", "delivered", "", "delivered"}}, []string{"s2", "s1"}},
		{"one named for a newer line, then for an older one", []delivery{{newer, "accepted", "pending", "pending", ""}, {older, "accepted", "pending", "pending", ""}, {older, "concluded", "delivered", "", "delivered"}}, []string{"s2", "s1"}},
		{"an older line is concluded after an unfinished newer one", []delivery{{older, "accepted", "pending", "", ""}, {newer, "accepted", "pending", "", "pending"}, {older, "concluded", "delivered", "delivered", ""}}, both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := twoSessionRoom(t, func(string) map[string]string { return map[string]string{older: "a line", newer: "a line"} })
			for i, d := range tc.deliveries {
				msg := testPending("C1", d.ts, "a line").inbound
				msg.injectionStartedAt = start.Add(-3 * time.Minute)
				receipt := deliveryReceipt{present: true, id: "r-" + d.ts, status: d.status, postStatus: 200}
				for _, m := range []deliveryReceiptMember{{SessionID: "s1", Status: d.s1}, {SessionID: "s2", Status: d.s2}} {
					if m.Status != "" {
						receipt.members = append(receipt.members, m)
					}
				}
				if _, err := cfg.inboundJournal.record(cfg, msg, receipt, d.phase); err != nil {
					t.Fatalf("delivery %d: %v", i, err)
				}
			}
			check := func(when string, j *inboundJournal) {
				t.Helper()
				if got := j.sessionsOf("C1"); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("%s: sessions = %q, want %q", when, got, tc.want)
				}
			}
			check("after the deliveries", cfg.inboundJournal)
			observeOnce(t, cfg, start)
			check("after a pass of the observer", cfg.inboundJournal)
			observeOnce(t, cfg, start.Add(5*time.Second))
			check("after another pass", cfg.inboundJournal)
			cfg.inboundJournal = &inboundJournal{dir: cfg.inboundJournal.dir}
			observeOnce(t, cfg, start.Add(10*time.Second))
			check("after a restart", cfg.inboundJournal)
		})
	}
}

// A pass that cannot read the journal to its end does not bring an older list
// back.
func TestABrokenJournalReadKeepsAChannelsSessions(t *testing.T) {
	now := time.Now().UTC().Add(-24 * time.Hour)
	j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
	note := func(ts string, sessions ...string) {
		t.Helper()
		if err := j.append(inboundJournalRecord{Phase: "accepted", Status: "delivered", Channel: "C1", MessageTS: ts, ProofKind: "extmsg", TargetSessions: sessions}); err != nil {
			t.Fatal(err)
		}
	}
	note("1799000000.000100", "s2")
	// A folder in place of a file, sorted between the two days.
	if err := os.Mkdir(filepath.Join(j.dir, now.Format("20060102")+".z.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	note("1799000060.000100", "s1", "s2")
	o := &ingestionObserver{cfg: config{inboundJournal: j}, now: func() time.Time { return now }}
	if err := o.step(context.Background()); err == nil {
		t.Fatal("the pass read the journal to its end")
	}
	if got := j.sessionsOf("C1"); !reflect.DeepEqual(got, []string{"s1", "s2"}) {
		t.Errorf("sessions = %q, want those of the last delivery", got)
	}
	// Nor does it take away a session that an answer named after that delivery:
	// it reads the delivery's own row again and not the ones behind it.
	if err := j.append(inboundJournalRecord{Phase: "accepted", Status: "pending", Channel: "C1", MessageTS: "1799000030.000100", ProofKind: "extmsg", TargetSessions: []string{"s3"}}); err != nil {
		t.Fatal(err)
	}
	// The delivery's own row stands before the folder that stops the pass.
	today := now.Format("20060102")
	raw, err := os.ReadFile(filepath.Join(j.dir, today+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(raw), "\n")
	if err := os.WriteFile(filepath.Join(j.dir, now.Add(-24*time.Hour).Format("20060102")+".000001.jsonl"), []byte(first+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := o.step(context.Background()); err == nil {
		t.Fatal("the pass read the journal to its end")
	}
	if got := j.sessionsOf("C1"); !reflect.DeepEqual(got, []string{"s1", "s2", "s3"}) {
		t.Errorf("sessions after a broken pass = %q, want the one that was named since as well", got)
	}
}

// A line that one of two sessions has, or reacted to, is still lost for the
// other one: it is given up, and one mail says so. The observer has seen the
// line before it in both sessions, as it has in every running city.
func TestOneSessionsCopyDoesNotHideAnothersLoss(t *testing.T) {
	for _, reacted := range []bool{false, true} {
		t.Run(fmt.Sprintf("reacted=%t", reacted), func(t *testing.T) {
			start := time.Now().UTC().Truncate(time.Second)
			earlier, line := slackTSFromTime(start.Add(-2*time.Minute)), slackTSFromTime(start)
			now := start.Add(-119 * time.Second)
			cfg := twoSessionRoom(t, func(session string) map[string]string {
				lines := map[string]string{earlier: "an earlier line"}
				if session == "s2" && !reacted && now.After(start) {
					lines[line] = "a line"
				}
				return lines
			})
			r := cfg.inboundRecovery
			r.now = func() time.Time { return now }
			alerts, mails := pendingHoldAlerts(t, line)
			r.deadLetterAlerts = alerts
			if _, err := cfg.inboundJournal.record(cfg, testPending("C1", earlier, "an earlier line").inbound, deliveryReceipt{present: true, id: "r0", status: "delivered", postStatus: 200,
				members: []deliveryReceiptMember{{SessionID: "s1", Status: "delivered"}, {SessionID: "s2", Status: "delivered"}}}); err != nil {
				t.Fatal(err)
			}
			observeOnce(t, cfg, now)
			now = start.Add(20 * time.Second)
			if err := r.hold(testPending("C1", line, "a line"), deliveryReceipt{}, true); err != nil {
				t.Fatal(err)
			}
			if reacted {
				cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: line, SessionID: "s2", Emoji: "eyes"})
			}
			for now.Sub(start) < 32*time.Minute {
				now = now.Add(5 * time.Second)
				r.tick(false)
			}
			alerts.wait()
			if e := r.state.Entries["C1|"+line]; !e.DeliveredAt.IsZero() || mails.Load() != 1 {
				t.Errorf("delivered at %s with %d loss mails, want it given up with one: s1 never got it", e.DeliveredAt, mails.Load())
			}
		})
	}
}
