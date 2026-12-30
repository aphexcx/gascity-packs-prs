package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// queuedBundle is one bundle of testdata/queued_checklist.json. gc's own
// functions wrote its block: formatExtmsgNotifyReminder each chat line,
// formatNudgeInjectOutput the bundle around them.
type queuedBundle struct {
	Name  string `json:"name"`
	Lines []struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
		Thread  string `json:"thread"`
		Text    string `json:"text"`
	} `json:"lines"`
	Unproven bool   `json:"unproven"` // nobody can say where its items end
	Block    string `json:"block"`
}

// A person's text can hold lines that begin like an item of gc's bundle. Where
// they cannot be gc's, every line of the bundle has arrived and none is told as
// lost. Where they can, the bundle proves nothing. A line that is not in it is told
// either way, also when a neighbour that did arrive has a checklist or quotes that
// line as gc would have written it.
func TestAChecklistInAHandedOverBundleHidesNoLine(t *testing.T) {
	raw, err := os.ReadFile("testdata/queued_checklist.json")
	if err != nil {
		t.Fatal(err)
	}
	var bundles []queuedBundle
	if err := json.Unmarshal(raw, &bundles); err != nil {
		t.Fatal(err)
	}
	if len(bundles) == 0 {
		t.Fatal("no bundle")
	}
	const missingTS = "1700000000.000900"
	for _, b := range bundles {
		t.Run(b.Name, func(t *testing.T) {
			t.Parallel()
			at := time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC)
			now := at
			j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
			cfg := config{inboundJournal: j}
			hand := func(channel, ts, thread, text string) {
				line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: channel, Kind: "room"},
					Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: ts, ReplyToMessageID: thread, Text: text}
				for _, phase := range []string{"accepted", "concluded"} {
					if _, err := j.record(cfg, line, queuedForReplacementReceipt("ir-"+ts, "s1", 60), phase); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := map[string]string{missingTS: "delivered_unseen"}
			hand("C1", missingTS, "", "the line that never came")
			for _, line := range b.Lines {
				hand(line.Channel, line.TS, line.Thread, line.Text)
				if want[line.TS] = "ingested"; b.Unproven {
					want[line.TS] = "delivered_unseen"
				}
			}

			handedOver := at.Add(time.Minute)
			entry := hookEntry(t, "hook-bundle", handedOver, b.Block)
			told := map[string]time.Duration{}
			o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
				fetch: func(context.Context, string) ([]json.RawMessage, error) {
					if now.Before(handedOver) {
						return nil, nil
					}
					return []json.RawMessage{entry}, nil
				},
				notify: func(_ context.Context, batch []inboundJournalRecord) error {
					for _, r := range batch {
						told[r.MessageTS] = now.Sub(at)
					}
					return nil
				}}
			for ; !now.After(at.Add(ingestionQueuedWindow + time.Minute)); now = now.Add(30 * time.Second) {
				if err := o.step(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			got := map[string]string{}
			for _, row := range ingestionJournalRows(t, j) {
				if row.Phase == "ingestion" || row.Phase == "ingestion_alert" {
					got[row.MessageTS] = row.Status
				}
			}
			for ts, status := range want {
				after, lost := told[ts]
				if got[ts] != status || lost != (status == "delivered_unseen") || lost && after < ingestionQueuedWindow {
					t.Errorf("line %s: got %q, told as lost %v (after %v), want %q; the bundle:\n%s", ts, got[ts], lost, after, status, b.Block)
				}
			}
		})
	}
}
