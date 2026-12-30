package main

import (
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// company_shared_room_paths_test.go — an outside bot's lookups overwrite its
// receipt: once for each lookup that Slack refuses, and once more at the end.
// The file's name is built from the team, channel and ts of the event. No value
// in an event may lead those writes out of the receipt store (REVIEW.md, the
// rule on paths from inbound data). All of it runs in the test's own folder.

// outsideTree is what lies under base but not in the receipt store: each path
// with its mode and its content (or a link's target).
func outsideTree(t *testing.T, base, store string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == store {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		said := info.Mode().String()
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			said += " " + target
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			said += " " + string(data)
		}
		tree[path] = said
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", base, err)
	}
	return tree
}

// wantSameTree fails for every path outside the store that came, went or changed.
func wantSameTree(t *testing.T, before, after map[string]string) {
	t.Helper()
	for path, said := range before {
		if after[path] != said {
			t.Errorf("a file outside the receipt store changed or went: %s\nwas %q\nis  %q", path, said, after[path])
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("a file outside the receipt store was made: %s", path)
		}
	}
}

// hostileRoom is newBotRoom for a room whose own ids are the event's, with
// victims outside the store at the places that the ids would lead to.
func hostileRoom(t *testing.T, base string, origin ReceiptOrigin) (*companyHarness, *botLookups, func(time.Duration)) {
	t.Helper()
	h, _, lookups, sweeps := newBotRoom(t, `{"ok":false,"error":"access_denied"}`)
	df, bf := baseDirectoryFile(), baseBindingsFile()
	df.Rooms[0].TeamID, df.Rooms[0].ChannelID = origin.TeamID, origin.ChannelID
	h.ingressDir = filepath.Join(base, "city", "chat-ingress")
	h.dirPath = filepath.Join(base, "city", "company_directory.json")
	h.bindPath = filepath.Join(base, "city", "company_bindings.json")
	files := map[string][]byte{h.dirPath: marshalDirectory(t, df), h.bindPath: marshalBindings(t, bf)}
	for _, victim := range []string{"victim", "city/victim", "deep/x/log"} {
		files[filepath.Join(base, victim)] = []byte("a file of the user")
		files[filepath.Join(base, victim+".json")] = []byte(`{"a":"file of the user"}`)
	}
	for path, data := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now, authors := h.gw.now, h.gw.authors
	h.reopen(t, h.gw.cfg.gcAPIBase, 4)
	h.gw.now, h.gw.authors = now, authors
	h.openBarrier()
	return h, lookups, sweeps
}

// TestOutsideBotsReceiptStaysInItsStore — for every part of the receipt's name,
// "../", an absolute path and their kin: the receipt is parked, scheduled again
// and ended in its store, and no file outside the store comes, goes or changes.
func TestOutsideBotsReceiptStaysInItsStore(t *testing.T) {
	const absolute = "ABSOLUTE" // stands for the absolute path of the victim
	values := map[string]string{
		"one up":               "../victim",
		"two up":               "../../victim",
		"out of its name":      "/../victim",
		"one up from a folder": "/../../victim",
		"two up from a folder": "/../../../victim",
		"far up":               strings.Repeat("../", 40) + "victim",
		"up and down again":    "/../../../deep/x/log",
		"an absolute path":     absolute,
		"a bare up":            "..",
		"a hidden name":        ".victim",
		"a NUL":                "/../../victim\x00",
		"a backslash":          `..\..\victim`,
		"a long name":          strings.Repeat("a", 4096),
	}
	for _, part := range []string{"team", "channel", "ts", "every other field"} {
		for _, name := range slices.Sorted(maps.Keys(values)) {
			t.Run(part+"/"+name, func(t *testing.T) {
				base := t.TempDir()
				value := values[name]
				if value == absolute {
					value = filepath.Join(base, "victim")
				}
				origin := baseOrigin()
				ev := botEvent("B0OUTSIDE", "", "", "", "", "hello", nil)
				event := "Ev-1"
				switch part {
				case "team":
					origin.TeamID = value
				case "channel":
					origin.ChannelID = value
				case "ts":
					origin.TS = value
				default:
					ev.User, ev.ThreadTS, ev.Text, event = value, value, value, value
					if !strings.Contains(value, "\x00") { // Slack cannot be asked about such a bot
						ev.BotID = value
					}
				}
				ev.Type, ev.Channel, ev.TS = "message", origin.ChannelID, origin.TS
				h, lookups, sweeps := hostileRoom(t, base, origin)
				before := outsideTree(t, base, h.ingressDir)

				raw, err := json.Marshal(ev)
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				if !h.gw.tryHandleEvent(w, httptest.NewRequest(http.MethodPost, "/slack/events", nil), slackEventEnvelope{
					Type: "event_callback", TeamID: origin.TeamID, APIAppID: "A0SWITCH", EventID: event, Event: raw,
				}, h.gw.agentAppsSnapshot()) || w.Code != http.StatusOK {
					t.Fatalf("the room did not take the event: %d", w.Code)
				}
				h.wait()
				sweeps(35 * time.Minute) // the last lookup is due after 31

				wantSameTree(t, before, outsideTree(t, base, h.ingressDir))
				// Both writes ran: a receipt that is not at its end would prove nothing.
				r, err := h.receipts.Get(origin)
				if got := lookups.n.Load(); statusOf(r) != ingressStatusNoDelivery || got != companyPeerRecoveryMaxAttempts {
					t.Errorf("after %d lookups the receipt is %q (%q), err %v, want %q after %d",
						got, statusOf(r), reasonOf(r), err, ingressStatusNoDelivery, companyPeerRecoveryMaxAttempts)
				}
				files, err := h.receipts.receiptFiles()
				if err != nil || len(files) != 1 || filepath.Dir(files[0]) != h.ingressDir {
					t.Errorf("receipts in the store = %q, err %v, want one file in %s", files, err, h.ingressDir)
				}
			})
		}
	}
}

// TestOutsideBotsReceiptLinkIsNotFollowed — a sender cannot make a link in the
// store: nothing it sends is written there under a name of its choice. Should
// one stand in the receipt's place all the same, neither write goes through it.
func TestOutsideBotsReceiptLinkIsNotFollowed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lookups int // refused before this one
	}{
		{"the write that schedules the next lookup", 1},
		{"the write that ends the receipt", companyPeerRecoveryMaxAttempts - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, origin := t.TempDir(), baseOrigin()
			h, _, _ := hostileRoom(t, base, origin)
			raw, err := json.Marshal(botEvent("B0OUTSIDE", "", "", origin.TS, "", "hello", nil))
			if err != nil {
				t.Fatal(err)
			}
			r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusReceived,
				Reason: peerParkResolutionPending, RecoveryReason: peerParkResolutionPending, RecoveryAttempts: tc.lookups}
			if created, _, err := h.receipts.Admit(r); err != nil || !created {
				t.Fatalf("admit: created=%v err=%v", created, err)
			}
			// The link leads to a true copy, so that a write that follows it finds
			// the generation it expects.
			inStore := h.receipts.pathForID(receiptID(origin))
			data, err := os.ReadFile(inStore)
			if err != nil {
				t.Fatal(err)
			}
			copied := filepath.Join(base, "victim.json")
			if err := os.WriteFile(copied, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(inStore); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(copied, inStore); err != nil {
				t.Fatal(err)
			}
			before := outsideTree(t, base, h.ingressDir)
			logs, restore := captureLog(t)
			defer restore()

			if lookups, parked := h.gw.parkUnresolvedAuthor(r, h.dirStore.Snapshot(), decodeCompanyMessage(origin, raw)); !parked {
				h.gw.finalizeNoDelivery(r, wakeReasonUnknownBot, lookups)
			}

			wantSameTree(t, before, outsideTree(t, base, h.ingressDir))
			if !strings.Contains(logs(), "read for update") {
				t.Errorf("the write did not come as far as the link:\n%s", logs())
			}
		})
	}
}
