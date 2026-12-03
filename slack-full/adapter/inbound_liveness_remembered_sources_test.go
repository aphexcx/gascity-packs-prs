package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Where remembered threads come from, besides a live reply: a session's
// delivered post through /publish, and — on the first start after the
// upgrade — the own-thread registry the adapter already keeps.

// A session's reply posted into a three-day-old thread makes it one the
// session took part in: a founder's answer under it, written while the socket
// is down, reaches gc after the reconnect.
func TestPublishedThreadIsRememberedForTheNextOutage(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: base}
	hist := newFakeHistory()
	cfg := rememberedTestConfig(t)
	l := newTestLiveness(t, cfg, hist, clock)
	rec := &deliveryRecorder{status: http.StatusOK}
	l.deliver = rec.deliver
	cfg.inboundLiveness = l

	parentTS := tsAt(base, -72*time.Hour)
	posted := tsAt(base, time.Minute)
	recordDeliveredPublish(cfg, "C1", parentTS, posted, "sess-1")

	answer := rememberedReply(tsAt(base, 5*time.Minute), parentTS, "an answer to the session's reply")
	sessionPost := histMsg(posted, "", "the session's reply")
	sessionPost.BotID = "B1"
	sessionPost.ThreadTS = parentTS
	hist.threads["C1|"+parentTS] = []slackHistoryMessage{sessionPost, answer}

	clock.t = base.Add(20 * time.Minute)
	l.probe(context.Background(), probeModeReconnect, "socket reconnect")

	counts, _ := deliveredByTS(rec.all())
	if counts[answer.TS] != 1 {
		t.Fatalf("the answer under the session's reply was delivered %d times, want once", counts[answer.TS])
	}
}

// The own-thread registry at start: a thread a session posted in the day
// before the upgrade is read after the first outage; one last posted in eight
// days ago (past the seven days a thread is remembered) is not read at all.
func TestOwnThreadRegistrySeedsTheRememberedThreadsAtStart(t *testing.T) {
	now := time.Now().UTC()
	recent := slackTSFromTime(now.Add(-72 * time.Hour))
	stale := slackTSFromTime(now.Add(-240 * time.Hour))
	records := []ownThreadRecord{
		{ChannelID: "C1", RootTS: recent, Sessions: []string{"sess-1"}, UpdatedAt: now.Add(-24 * time.Hour)},
		{ChannelID: "C1", RootTS: stale, Sessions: []string{"sess-1"}, UpdatedAt: now.Add(-8 * 24 * time.Hour)},
	}
	data, _ := json.Marshal(records)
	path := filepath.Join(t.TempDir(), "own_threads.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := newOwnThreadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}

	cfg := rememberedTestConfig(t)
	cfg.ownThreads = reg
	hist := newFakeHistory()
	l := newInboundLiveness(cfg, hist)
	clock := &fakeClock{t: l.startedAt}
	l.now = clock.now
	rec := &deliveryRecorder{status: http.StatusOK}
	l.deliver = rec.deliver

	start := l.startedAt
	inRecent := rememberedReply(slackTSFromTime(start.Add(5*time.Minute)), recent, "an answer in the recent thread")
	inStale := rememberedReply(slackTSFromTime(start.Add(6*time.Minute)), stale, "an answer in the stale thread")
	hist.threads["C1|"+recent] = []slackHistoryMessage{inRecent}
	hist.threads["C1|"+stale] = []slackHistoryMessage{inStale}

	clock.t = start.Add(20 * time.Minute)
	m := hist.mark()
	l.probe(context.Background(), probeModeReconnect, "socket reconnect")

	counts, _ := deliveredByTS(rec.all())
	if counts[inRecent.TS] != 1 {
		t.Fatalf("the answer in the registry's thread was delivered %d times after the first outage, want once", counts[inRecent.TS])
	}
	for _, c := range hist.repliesSince(m) {
		if threadOfCall(c) == "C1|"+stale {
			t.Fatalf("the thread last posted in eight days ago was read (%s), want it not remembered", c)
		}
	}
	if counts[inStale.TS] != 0 {
		t.Fatalf("the answer in the stale thread was delivered %d times, want none", counts[inStale.TS])
	}
}
