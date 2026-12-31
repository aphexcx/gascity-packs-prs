package main

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// company_quick_reply_paths_test.go: a reply that waits for the post above it has its
// receipt overwritten, once for each pass and once for each sweep that has no place for
// it. The file's name is built from the team, the channel and the timestamp of the event.
// No value there may lead those writes out of the receipt store (REVIEW.md, the rule on
// paths from inbound data). All of it runs in the test's own folder. No link is tried: a
// sender cannot make one, since the store writes plain files under names of its own.

func TestWaitingReplysReceiptStaysInItsStore(t *testing.T) {
	const (
		absolute = "ABSOLUTE" // stands for the absolute path of the victim
		root     = "1700000001.137000"
		post     = "1700000002.137000"
		reply    = "1700000003.137000"
	)
	values := map[string]string{
		"one up":               "../victim",
		"two up":               "../../victim",
		"one up from a folder": "/../../victim",
		"two up from a folder": "/../../../victim",
		"far up":               strings.Repeat("../", 40) + "victim",
		"up and down again":    "/../../../deep/x/log",
		"an absolute path":     absolute,
		"a bare up":            "..",
		"a NUL":                "/../../victim\x00",
		"nothing hostile":      "",
	}
	for _, call := range []struct {
		name  string
		write func(t *testing.T, h *companyHarness, r *IngressReceipt)
	}{
		{"the write of the wait", func(t *testing.T, h *companyHarness, r *IngressReceipt) {
			msg := CompanyMessage{TeamID: r.Origin.TeamID, ChannelID: r.Origin.ChannelID, TS: reply, ThreadTS: root, UserID: "U0HUMAN01", Text: "any update?"}
			if waits, _, err := h.gw.waitsForPostAbove(h.dirStore.Snapshot(), r, msg, RouteDecision{Author: AuthorHuman}); !waits || err != nil {
				t.Errorf("the reply waits: %t, %v; want it to wait, or this shows nothing", waits, err)
			}
		}},
		{"the count of a sweep without a place", func(_ *testing.T, h *companyHarness, r *IngressReceipt) {
			r.Reason, r.RecoveryReason = companyReasonPostAbove, companyReasonPostAbove
			h.gw.countScanWithoutPlace([]*IngressReceipt{r})
		}},
	} {
		for _, part := range []string{"team", "channel", "ts"} {
			for _, name := range slices.Sorted(maps.Keys(values)) {
				t.Run(call.name+"/"+part+"/"+name, func(t *testing.T) {
					base := t.TempDir()
					origin := roomOrigin(reply)
					value := values[name]
					if value == absolute {
						value = filepath.Join(base, "victim")
					}
					field := map[string]*string{"team": &origin.TeamID, "channel": &origin.ChannelID, "ts": &origin.TS}[part]
					if value != "" {
						*field = value
					}
					h, _, _ := hostileRoom(t, base, origin)
					above, _ := json.Marshal(rileyThreadPost(post, root, "on it"))
					event, _ := json.Marshal(replyIn(root, reply, "any update?"))
					r := &IngressReceipt{Origin: origin, Status: ingressStatusReceived, Event: event, ThreadRootTS: root}
					for _, admitted := range []*IngressReceipt{
						{Origin: ReceiptOrigin{TeamID: origin.TeamID, ChannelID: origin.ChannelID, TS: post}, Status: ingressStatusReceived, Event: above, ThreadRootTS: root},
						r,
					} {
						if created, _, err := h.receipts.Admit(admitted); err != nil || !created {
							t.Fatalf("admit: %t %v", created, err)
						}
					}
					before := outsideTree(t, base, h.ingressDir)

					call.write(t, h, r)

					wantSameTree(t, before, outsideTree(t, base, h.ingressDir))
					got, err := h.receipts.Get(origin)
					if err != nil || got == nil || got.Reason != companyReasonPostAbove || got.RecoveryAttempts != 1 {
						t.Errorf("the receipt in its store: %+v, %v, want the first pass of a reply that waits", got, err)
					}
					files, err := h.receipts.receiptFiles()
					if err != nil || len(files) != 2 {
						t.Errorf("receipts in the store = %q, %v, want the post's and the reply's", files, err)
					}
				})
			}
		}
	}
}
