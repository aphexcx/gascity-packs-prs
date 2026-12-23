package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjarmak/gc-slack-adapter/internal/neversilent"
)

// The Python side backs an ordinary room reply with an intent (op "room") and
// posts it with the metadata event type gc_room_reply. The adapter reads both:
// the intents folder when it matches a result, the metadata when it routes the
// reply's echo. These tests pin that neither one parks or changes a wake, and
// that the echo is kept with the nonce the reply is looked up by.

// writeRoomIntent writes a seat's room reply the way slack_company_outbound.py
// does: the seat is both source and target, and its session is no
// requester_session. It is unconfirmed when postedTS is empty.
func writeRoomIntent(t *testing.T, dir, agent, bot, nonce, postedTS string) {
	t.Helper()
	status := companyIntentStatusPosted
	if postedTS != "" {
		status = "published"
	}
	data, err := json.Marshal(map[string]any{
		"schema_version": 1, "nonce": nonce, "op": "room", "metadata_nonce": nonce,
		"retry_seq": 0, "status": status, "attempts": 1, "max_attempts": 3,
		"created_at": "2026-07-17T12:00:00Z", "updated_at": "2026-07-17T12:00:00Z",
		"retry_deadline": "2026-07-17T12:02:00Z", "ttl_seconds": 86400,
		"source_agent": agent, "source_app_id": "A0AAAAAA1", "source_bot_user_id": bot,
		"target_agent": agent, "target_bot_user_id": bot,
		"team_id": testTeam, "channel_id": testChannel, "room": "orchestrator-team",
		"human_root_ts": humanRootTS, "requester_session": "", "session": agent + "-main",
		"body_sha256": fixtureBodySH, "posted_ts": postedTS,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, nonce+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestRoomReplyIntentParksNoResult: both seats of a delegation have a room
// reply in flight in the same thread. The result is claimed as before, and one
// with no record is ordinary peer input: a park there waits for a delegation,
// and a room reply is none.
func TestRoomReplyIntentParksNoResult(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		env := peerTestEnv(t)
		writeRoomIntent(t, env.intentsDir, "ollie", botOllie, "gcs-room-ollie0000000", "")
		writeRoomIntent(t, env.intentsDir, "riley", botRiley, "gcs-room-riley0000000", "")
		want, key := wakeKindPeerInput, ""
		if recorded {
			want, key = wakeKindPeerResult, writeRecord(t, env, pendingRecord(delegationTS))
		}
		riley, wakes := peerAgents(t)
		out, park, err := env.resolvePeerWakes(resultMessage(fixtureNonce, delegationTS), riley, wakes)
		if err != nil || park != "" || len(out) != 1 {
			t.Fatalf("recorded=%v: out=%+v park=%q err=%v, want one wake", recorded, out, park, err)
		}
		if out[0].Agent.Name != "ollie" || out[0].Kind != want || out[0].DelegationKey != key {
			t.Errorf("recorded=%v: woke %+v, want ollie as %s with record %q", recorded, out[0], want, key)
		}
	}
}

// TestRoomReplyEchoIsKeptWithItsNonce: the echo of a room reply is a receipt
// with the metadata Slack sent, whether the reply tags a seat or nobody, and
// the seat it tags wakes as it would without metadata, also while the reply's
// own intent and another of the same seat are still unconfirmed.
func TestRoomReplyEchoIsKeptWithItsNonce(t *testing.T) {
	const nonce = "gcs-room0000000000000"
	for _, tc := range []struct{ name, text, woken, status string }{
		{"tags a seat", "<@" + botRiley + "> done", "riley", ingressStatusDelivered},
		{"tags nobody", "done", "", ingressStatusNoDelivery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			df, bf := baseDirectoryFile(), baseBindingsFile()
			h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
			h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
				"B0OLLIE": {UserID: botOllie, AppID: "A0AAAAAA1"},
			}}
			h.openBarrier()
			writeRoomIntent(t, h.intentsDir, "ollie", botOllie, nonce, "")
			writeRoomIntent(t, h.intentsDir, "ollie", botOllie, "gcs-room1111111111111", "")

			ev := botEvent("B0OLLIE", botOllie, "A0AAAAAA1", "1700000000.000700", humanRootTS, tc.text,
				json.RawMessage(`{"event_type":"gc_room_reply","event_payload":{"v":1,"nonce":"`+nonce+`"}}`))
			if _, handled := h.admitViaHandler(t, ev, 0); !handled {
				t.Fatal("the echo was not handled")
			}
			h.wait()

			r, err := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ev.TS})
			if err != nil || r == nil {
				t.Fatalf("receipt = %+v, err = %v", r, err)
			}
			if r.Status != tc.status {
				t.Errorf("status = %q reason = %q, want %s", r.Status, r.Reason, tc.status)
			}
			body, _ := h.receipts.loadBody(r)
			meta := parseMessageMetadata(decodeCompanyMessage(r.Origin, body).Metadata)
			if meta.EventType != "gc_room_reply" || parseResultPayload(meta.EventPayload).Nonce != nonce {
				t.Errorf("saved metadata = %+v, want gc_room_reply with nonce %s", meta, nonce)
			}
			var woken string
			for _, td := range r.Targets {
				woken += td.Agent
				if td.Kind != wakeKindPeerInput || td.DelegationKey != "" {
					t.Errorf("target = %+v, want keyless peer_input", td)
				}
			}
			if woken != tc.woken {
				t.Errorf("woken = %q, want %q", woken, tc.woken)
			}
		})
	}
}

// TestRoomReplyKeepsTheThreadOfItsActivity: the script records a room reply as
// session activity with its thread. The adapter reads published intents for
// activity first, and those have no thread; the reply's intent must not become
// a second record that hides the first.
func TestRoomReplyKeepsTheThreadOfItsActivity(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	e, err := neversilent.New(neversilent.Options{Enabled: true, Path: state, HealthFile: filepath.Join(dir, "health.json"),
		Post: func(context.Context, neversilent.Message, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	intents := filepath.Join(dir, "intents")
	writeRoomIntent(t, intents, "teams.riley", botRiley, "gcs-room0000000000000", "1700000000.000700")
	activity, _ := json.Marshal(map[string]string{
		"conversation": testChannel, "thread": humanRootTS, "session": "teams.riley-main",
		"at": "2023-11-14T22:13:20.000700+00:00",
	})
	if err := companyWriteFileAtomic(filepath.Join(dir, ".gc", "slack", "never-silent-acts", "reply.json"), activity); err != nil {
		t.Fatal(err)
	}
	cfg := config{cityPath: dir, neverSilent: e, companyIntentsDir: intents}
	for range 2 {
		if err := cfg.reconcileNeverSilent(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Acts []struct {
			Conversation, Thread, Session string
			At                            time.Time
		}
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Acts) != 1 || saved.Acts[0].Thread != humanRootTS || saved.Acts[0].Session != "teams.riley-main" {
		t.Errorf("activity = %+v, want one record with thread %s", saved.Acts, humanRootTS)
	}
}
