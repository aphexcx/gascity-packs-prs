package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Acknowledged delivery's poll reads the target's transcript and settles a line that
// stands there: it drops its copy, and its drain never posts the line again. A line
// that gc's tool hook gave to a conversation on its way out counts only when that
// conversation finished a turn after it. Else the next conversation gets it, once.
func TestAckedPollAndALineOfALeavingConversation(t *testing.T) {
	const (
		bead, before, after = "session-of-the-seat", "conversation-before", "conversation-after"
		channel, ts         = "DTEST01", "1767348000.000100"
	)
	noon := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	ends := func(conv, stop string) []json.RawMessage {
		return []json.RawMessage{fakeAssistantEntry(conv, "end", noon.Add(8*time.Second), stop)}
	}
	for name, tc := range map[string]struct {
		request, rest []json.RawMessage // before and after the hook gave the line
		acked         bool
	}{
		"a living conversation":                {nil, nil, true},
		"it asked for its end":                 {fakeHandoffRequestEntries(before, noon.Add(2*time.Second)), nil, false},
		"it goes on with its turn":             {fakeHandoffRequestEntries(before, noon.Add(2*time.Second)), ends(before, "tool_use"), false},
		"it finished the turn":                 {fakeHandoffRequestEntries(before, noon.Add(2*time.Second)), ends(before, "end_turn"), true},
		"its handoff failed":                   {failedHandoffEntries(t, before, noon.Add(2*time.Second)), nil, true},
		"another conversation finished a turn": {fakeHandoffRequestEntries(before, noon.Add(2*time.Second)), ends("conversation-3", "end_turn"), false},
	} {
		t.Run(name, func(t *testing.T) {
			now := noon
			city := newFakeHandoffCity(bead, before, func() time.Time { return now })
			city.autoAppendNewConv = false
			city.inboundReceipts[ts] = `{"delivery":{"receipt_id":"ir-tool-call","status":"pending","members":[{"session_id":"` + bead + `","status":"pending","delivered_bytes":0,"expected_bytes":120,"error":"waits for the session's next tool call; do not resend"}]}}`
			city.appendEntry(before, fakeUserEntry(before, "first", noon.Add(-time.Hour), "a long job"))
			cfg, _, fakeGC := newAckedHandoffHarness(t, city, &now, "inc-before")
			m := cfg.ackedDelivery
			id := ackedLiveDispatch(t, cfg, externalInboundMessage{
				ProviderMessageID: ts, Conversation: conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
				Actor: externalActor{ID: "UEXAMPLE1", DisplayName: "Example Person"}, Text: answeredLine,
				DedupKey: "slack-" + ts, ReceivedAt: noon, injectionStartedAt: noon,
			})
			entry := func() (state string, copied bool) {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.state.Entries[id].State, m.state.Entries[id].ReplayInbound != nil
			}
			given := func(conv, text string) {
				shown := gcToolContext(fakeExtmsgReminder(channel, "Example Person", text, ts, ""))
				city.appendEntry(conv, inConversation(t, conv, toolHookEntry(t, "given-"+conv, now, "PostToolUse", shown)))
			}
			for _, e := range tc.request {
				city.appendEntry(before, e)
			}
			now = noon.Add(5 * time.Second)
			given(before, city.extmsgPosts[0].Text)
			for _, e := range tc.rest {
				city.appendEntry(before, e)
			}

			now = noon.Add(10 * time.Second)
			m.verifyRenderedTranscripts(context.Background(), bead, "inc-before")
			if state, copied := entry(); (state == "acked") != tc.acked || copied == tc.acked {
				t.Fatalf("after the poll's look: state=%q, its copy kept=%t, want acked=%t and the copy kept only else", state, copied, tc.acked)
			}
			for i := 0; i < 5; i++ {
				now = now.Add(time.Minute)
				m.tick(context.Background())
			}
			if n := len(city.extmsgPosts); n != 1 {
				t.Fatalf("posted %d times into the same conversation, want 1", n)
			}

			// The next conversation: the drain posts what is still owed, once gc had the
			// time that a line in its queue gets, and the poll settles it there.
			city.setActiveConv(after)
			fakeGC.setIncarnation("inc-after")
			city.appendEntry(after, fakeUserEntry(after, "first-after", now, "an earlier turn"))
			want := 1
			if !tc.acked {
				want = 2
			}
			shown := false
			for end := now.Add(ingestionQueuedWindow + 5*time.Minute); now.Before(end); {
				now = now.Add(5 * time.Minute)
				m.tick(context.Background())
				if n := len(city.extmsgPosts); n == 2 && !shown {
					given(after, city.extmsgPosts[1].Text)
					shown = true
				}
			}
			if n := len(city.extmsgPosts); n != want || !strings.Contains(city.extmsgPosts[n-1].Text, answeredLine) {
				t.Fatalf("posted %d times in all, want %d", n, want)
			}
			if state, copied := entry(); state != "acked" || copied {
				t.Errorf("in the end: state=%q, its copy kept=%t, want acked and none", state, copied)
			}
		})
	}
}

// gc gave no answer to the post, and its tool hook has the line all the same. The
// ledger owes the line another try, but not beside the copy that stands in the
// conversation on its way out.
func TestAckedLineWithoutAnAnswerIsNotPostedBesideItsCopy(t *testing.T) {
	const (
		bead, before, after = "session-of-the-seat", "conversation-before", "conversation-after"
		channel, ts         = "DTEST01", "1767348000.000100"
	)
	for _, finishes := range []bool{false, true} {
		t.Run(map[bool]string{false: "it goes", true: "it finishes the turn"}[finishes], func(t *testing.T) {
			noon := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
			now := noon
			city := newFakeHandoffCity(bead, before, func() time.Time { return now })
			city.autoAppendNewConv = false
			city.appendEntry(before, fakeUserEntry(before, "first", noon.Add(-time.Hour), "a long job"))
			cfg, _, fakeGC := newAckedHandoffHarness(t, city, &now, "inc-before")
			m, answers, inner := cfg.ackedDelivery, false, fakeGC.inner
			fakeGC.inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || answers {
					inner.ServeHTTP(w, r)
					return
				}
				inner.ServeHTTP(httptest.NewRecorder(), r) // gc has the line
				http.Error(w, "no answer in time", http.StatusGatewayTimeout)
			})
			posts := func() int {
				city.mu.Lock()
				defer city.mu.Unlock()
				return len(city.extmsgPosts)
			}
			given := func(conv string, post int) {
				shown := gcToolContext(fakeExtmsgReminder(channel, "Example Person", city.extmsgPosts[post].Text, ts, ""))
				city.appendEntry(conv, inConversation(t, conv, toolHookEntry(t, "given-"+conv, now, "PostToolUse", shown)))
			}

			// say is the live road: the ledger first, and a post unless its drain made it.
			say := func(ts, text string) (id string, err error) {
				id, tagged, _, err := m.Admit(externalInboundMessage{
					ProviderMessageID: ts, Conversation: conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
					Actor: externalActor{ID: "UEXAMPLE1", DisplayName: "Example Person"}, Text: text,
					DedupKey: "slack-" + ts, ReceivedAt: now, injectionStartedAt: now,
				}, nil, "UEXAMPLE1", "priority_user", "", "")
				if err != nil {
					t.Fatal(err)
				}
				inc, running, seat, _, drained := m.PrepareLiveDispatch(context.Background(), m.resolveTargetSession(channel, ""), id)
				if drained {
					return id, nil
				}
				tagged.ackedIncarnationKey = inc
				receipt, err := postInboundWithReceipt(cfg, tagged)
				m.RecordDispatchResult(id, seat, inc, running, receipt, err)
				return id, err
			}
			id, err := say(ts, answeredLine)
			if err == nil || posts() != 1 {
				t.Fatalf("posts=%d err=%v, want one without an answer", posts(), err)
			}
			for _, e := range fakeHandoffRequestEntries(before, noon) {
				city.appendEntry(before, e)
			}
			given(before, 0)
			for i := 0; i < 10; i++ {
				now = now.Add(time.Minute)
				answers = i > 4
				m.tick(context.Background())
			}
			if n := posts(); n != 1 {
				t.Fatalf("posted %d times while the line stood in the conversation on its way out, want 1", n)
			}

			want := 2
			if finishes {
				want = 1
				city.appendEntry(before, fakeAssistantEntry(before, "end", now, "end_turn"))
				m.tick(context.Background())
			}
			// The new incarnation is there before its transcript. The line then waits for
			// that, and stays before a newer one.
			fakeGC.setIncarnation("inc-after")
			m.tick(context.Background())
			if n := posts(); n != 1 {
				t.Fatalf("posted %d times before the next conversation could be read, want 1", n)
			}
			city.setActiveConv(after)
			city.appendEntry(after, fakeUserEntry(after, "first-after", now, "an earlier turn"))
			const newer = "1767348600.000100"
			if _, err := say(newer, "a newer line"); err != nil {
				t.Fatal(err)
			}
			if n := posts(); n != want+1 || city.extmsgPosts[n-1].ProviderMessageID != newer {
				t.Fatalf("posted %d times with the newer line, want %d and that one last", n, want+1)
			}
			if !finishes {
				given(after, 1)
			}
			for i := 0; i < 10; i++ {
				now = now.Add(time.Minute)
				m.tick(context.Background())
			}
			m.mu.Lock()
			state := m.state.Entries[id].State
			m.mu.Unlock()
			if n := posts(); n != want+1 || state != "acked" {
				t.Errorf("posted %d times in all, state=%q, want %d and acked", n, state, want+1)
			}
		})
	}
}
