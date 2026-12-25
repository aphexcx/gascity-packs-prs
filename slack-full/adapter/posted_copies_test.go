package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"
)

// The hold loop posts a line by itself, so its text can differ from the first
// copy's: without the lines of peers or of the same digest that stood beside it,
// or with another anchor. Once gc had answered such a copy, the adapter looked for
// that one only. When the first one had landed it went on posting the line and
// called it lost (gp-xfnj3).
func TestALineIsFoundByTheFirstCopyThatWasPosted(t *testing.T) {
	const root = "1700000000.000100"
	const butNotInS2 = ", but not in the channel's other session"
	const leftOut = ", which gc's last answer left out because it was not finished"
	const slow, unvouched, noRoute = "", `{"delivery":{"receipt_id":"r1","status":"failed"}}`, `{"delivery":{"receipt_id":"r2","status":"no_route"}}`
	type beside func(cfg *config, line *pendingChannelInbound, at func(second int) string) []pendingChannelInbound
	nothing := func(*config, *pendingChannelInbound, func(int) string) []pendingChannelInbound { return nil }
	peer := func(cfg *config, _ *pendingChannelInbound, at func(int) string) []pendingChannelInbound {
		cfg.peerContext.add(peerContextItem{Label: "example", Channel: "C1", TS: at(-1), Text: "a peer's line", inbound: testPending("C1", at(-1), "a peer's line").inbound})
		return nil
	}
	digest := func(_ *config, _ *pendingChannelInbound, at func(int) string) []pendingChannelInbound {
		return []pendingChannelInbound{testPending("C1", at(1), "a newer line")}
	}
	parent := func(cfg *config, line *pendingChannelInbound, _ func(int) string) []pendingChannelInbound {
		cfg.reminderTextBudget = 350
		line.inbound.ReplyToMessageID = root
		line.preamble = strings.Replace(earlierInThread, "\n", "\n@example: the first message\n", 1)
		line.threadAnchor, line.parentQuoted = "[reply in thread "+root+"]", root
		line.anchorWithParent = "[reply in thread " + root + "; parent @example: \"the first message\"]"
		return nil
	}
	for name, tc := range map[string]struct {
		beside beside
		second string        // gc's answer to the second copy
		shown  time.Duration // when the transcript shows the first copy, 0 = never
	}{
		"alone, the second copy got no answer":                                                   {nothing, slow, time.Second},
		"alone, the second copy not vouched for":                                                 {nothing, unvouched, time.Second},
		"parent named, no answer":                                                                {parent, slow, time.Second},
		"parent named, not vouched for":                                                          {parent, unvouched, time.Second},
		"parent named, no route before it shows":                                                 {parent, noRoute, time.Minute},
		"behind a peer's line, not vouched for":                                                  {peer, unvouched, time.Second},
		"behind a peer's line, no route before it shows":                                         {peer, noRoute, time.Minute},
		"in a digest, not vouched for":                                                           {digest, unvouched, time.Second},
		"in a digest, no route before it shows":                                                  {digest, noRoute, time.Minute},
		"parent named, it never landed":                                                          {parent, unvouched, 0},
		"behind a peer's line, it never landed":                                                  {peer, unvouched, 0},
		"in a digest, it never landed":                                                           {digest, unvouched, 0},
		"a direct message whose first post got no answer, behind a peer's line":                  {nil, noRoute, time.Second},
		"a direct message whose first post got no answer, behind a peer's line, it never landed": {nil, noRoute, 0},
		"behind a peer's line, not vouched for" + butNotInS2:                                     {peer, unvouched, time.Second},
		"a direct message whose first post got no answer, behind a peer's line" + butNotInS2:     {nil, noRoute, time.Second},
		"alone, the second copy not vouched for" + butNotInS2 + leftOut:                          {nothing, unvouched, time.Second},
		"behind a peer's line, not vouched for" + butNotInS2 + leftOut:                           {peer, unvouched, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now().UTC().Truncate(time.Second)
			at := func(second int) string { return slackTSFromTime(start.Add(time.Duration(second) * time.Second)) }
			now := start
			var first externalInboundMessage
			posts := map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if session, ok := strings.CutSuffix(req.URL.Path, "/transcript"); ok {
					session = path.Base(session)
					messages := []any{}
					if session == "s1" && tc.shown > 0 && now.Sub(start) >= tc.shown {
						text := channelReminder(extmsgEnvelopeShort, "C1", first.Text, first.ProviderMessageID, first.ReplyToMessageID)
						messages = append(messages, map[string]any{"type": "user", "uuid": "u1", "sessionId": "conversation-1",
							"timestamp": start.Add(tc.shown), "message": map[string]any{"role": "user", "content": text}})
					}
					json.NewEncoder(w).Encode(map[string]any{"id": session, "format": "raw", "messages": messages})
					return
				}
				body, _ := io.ReadAll(req.Body)
				var env struct {
					Message externalInboundMessage `json:"message"`
				}
				if err := json.Unmarshal(body, &env); err != nil || env.Message.ProviderMessageID == "" {
					return
				}
				answer := noRoute
				if first.ProviderMessageID == "" {
					first, answer = env.Message, unvouched
					if tc.beside == nil {
						answer = slow
					}
				} else if posts[env.Message.ProviderMessageID]++; posts[env.Message.ProviderMessageID] == 1 {
					answer = tc.second
				}
				if answer == slow {
					http.Error(w, "too slow", http.StatusGatewayTimeout)
					return
				}
				io.WriteString(w, answer)
			}))
			defer srv.Close()
			cfg := recoveryTestConfig(t, srv.URL)
			cfg.peerContext = newPeerContextBuffer()
			line := testPending("C1", at(0), lateLineText)
			line.body = lateLineText
			var batch []pendingChannelInbound
			if tc.beside == nil {
				peer(&cfg, &line, at)
			} else {
				others := tc.beside(&cfg, &line, at)
				batch = append([]pendingChannelInbound{line}, others...)
			}
			if err := installInboundRecovery(&cfg); err != nil {
				t.Fatal(err)
			}
			arrived := tc.shown > 0
			if strings.Contains(name, butNotInS2) {
				knowSessions(t, cfg, "C1", "s1", "s2")
				arrived = false
				if strings.HasSuffix(name, leftOut) {
					if err := cfg.inboundJournal.append(inboundJournalRecord{Phase: "accepted", Status: "pending", Channel: "C1", MessageTS: at(-30), ProofKind: "extmsg", TargetSessions: []string{"s1"}}); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				knowSessions(t, cfg, "C1", "s1")
			}
			r := cfg.inboundRecovery
			r.now = func() time.Time { return now }
			if batch == nil {
				raw, err := json.Marshal(slackMessageEvent{Type: "message", Channel: "C1", ChannelType: "im", User: "U1", TS: at(0), Text: lateLineText})
				if err != nil {
					t.Fatal(err)
				}
				processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", EventID: "Ev1", Event: raw}, func() {})
				if !strings.Contains(first.Text, "a peer's line") {
					t.Fatalf("the first copy = %q, want it behind the peer's line", first.Text)
				}
				// Else the receipt of a later copy would be booked for this text.
				if e := r.state.Entries["C1|"+at(0)]; e.Submission != nil || len(e.Posted) != 1 {
					t.Errorf("a copy that nobody answered: submission %v, earlier copies %v, want it with the earlier ones only", e.Submission, e.Posted)
				}
			} else if err := deliverCoalescedBatch(cfg, "C1", batch); err == nil {
				t.Fatal("the first copy was vouched for")
			} else {
				for _, p := range batch {
					cfg.coalescer.charge("C1", p, err)
				}
			}
			waiting := func() (keys []string) {
				for key, e := range r.state.Entries {
					if e.DeliveredAt.IsZero() {
						keys = append(keys, key)
					}
				}
				return keys
			}
			held := len(waiting())
			for now.Sub(start) < 32*time.Minute && len(waiting()) > 0 {
				now = now.Add(20 * time.Second)
				r.tick(false)
			}
			if held == 0 || arrived && len(waiting()) > 0 || !arrived && len(waiting()) != held {
				t.Errorf("of %d held lines %d are not known as delivered after %s: %q, posted again %v", held, len(waiting()), now.Sub(start), waiting(), posts)
			}
		})
	}
}

// The looks that go by gc's answers end a line at the first session that has it,
// and gc can name one session of a channel that has two. An earlier copy says
// nothing about the other: a line that it missed must not end without a word. So
// these looks do not take the earlier copies, whatever sessions gc named.
func TestAnEarlierCopyDoesNotEndALineByTheSessionsThatGCNamed(t *testing.T) {
	r, now := round2Recovery(t)
	msg := testPending("C1", slackTSFromTime(*now), lateLineText).inbound
	first := msg
	first.Text = "a peer's line\n\n" + lateLineText
	raw, err := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "sessionId": "conversation-1", "timestamp": now.Add(time.Second),
		"message": map[string]any{"role": "user", "content": channelReminder(extmsgEnvelopeShort, "C1", first.Text, msg.ProviderMessageID, "")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sessions := range [][]string{{"s1"}, {"s1", "s2"}, {"s2", "s1"}} {
		e := inboundRecoveryEntry{Inbound: msg, HeldAt: *now, UncertainSince: *now, TargetSessions: sessions}
		e.submitted(captureRecoverySubmission(first))
		e.submitted(captureRecoverySubmission(msg))
		r.state.Entries[recoveryKey(msg)] = e
		o := &ingestionObserver{cfg: config{inboundRecovery: r}, now: r.now}
		o.settleRecoveryBySessionProof(context.Background(), map[string][]json.RawMessage{"s1": {raw}, "s2": {}}, map[string]error{})
		if !r.state.Entries[recoveryKey(msg)].DeliveredAt.IsZero() {
			t.Errorf("gc named %q, and s1 has the first copy: the line is settled", sessions)
		}
	}
}

// The earlier copies outlast a restart, by the state file and by the history of
// dead letters. They stop counting when the sender deletes the message: a session
// that has the old text still has to hear of it.
func TestTheEarlierCopiesOfALineAreKept(t *testing.T) {
	r, now := round2Recovery(t)
	msg := testPending("C1", slackTSFromTime(*now), lateLineText).inbound
	key := recoveryKey(msg)
	copyWith := func(before string) *recoverySubmission {
		posted := msg
		posted.Text = before + lateLineText
		return captureRecoverySubmission(posted)
	}
	e := inboundRecoveryEntry{Inbound: msg, HeldAt: *now, DeadLetteredAt: *now, TargetSessions: []string{"s1"}, Reason: "not vouched for"}
	for _, before := range []string{"a peer's line\n\n", "", "", "another peer's line\n\n", "a peer's line\n\n", ""} {
		e.submitted(copyWith(before))
	}
	if len(e.Posted) != 3 {
		t.Errorf("%d earlier copies are kept, want each of the three texts once: %+v", len(e.Posted), e.Posted)
	}
	r.state.Entries[key] = e
	if err := r.saveLocked(); err != nil {
		t.Fatal(err)
	}
	if err := r.writeDead(e, time.Time{}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "sessionId": "conversation-1", "timestamp": now.Add(time.Second),
		"message": map[string]any{"role": "user", "content": channelReminder(extmsgEnvelopeShort, "C1", "a peer's line\n\n"+lateLineText, msg.ProviderMessageID, "")}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": "s1", "format": "raw", "messages": []json.RawMessage{raw}})
	}))
	defer srv.Close()
	found := func(r *inboundRecovery) bool {
		return findPostedLine(config{gcAPIBase: srv.URL, cityName: "test-city"}, func() time.Time { return *now }, r.state.Entries[key], []string{"s1"}) != nil
	}
	for from, state := range map[string]string{"the state file": r.path, "the history": r.path + ".lost"} {
		again, err := newInboundRecovery(state, r.deadDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := again.importDeadLetters(); err != nil {
			t.Fatal(err)
		}
		if !found(again) {
			t.Errorf("after a restart from %s the first copy is not known: %+v", from, again.state.Entries[key].Posted)
		}
		again.redact("C1", msg.ProviderMessageID)
		if found(again) {
			t.Errorf("from %s: the old text of a deleted message counts, and the session never hears of the deletion", from)
		}
	}
}
