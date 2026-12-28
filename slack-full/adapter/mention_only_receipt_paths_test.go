package main

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// When a tool hook gave a line to a conversation on its way out, the mention-only
// lane writes the line's receipt again. The receipt's name is built from the team,
// the channel and the timestamp of the event. No value there leads that write out of
// the store (REVIEW.md, the rule on paths from inbound data). A sender cannot make a
// link in the store: the adapter writes plain files only. One that somebody else put
// there is not followed.
func TestReceiptOfALeavingConversationStaysInItsStore(t *testing.T) {
	const hostile, link = "HOSTILE", "a link at the receipt's own path"
	for name, value := range map[string]string{
		"one up":                 "../victim",
		"one up from a folder":   "x/../../victim",
		"two up from a folder":   "x/../../../victim",
		"an absolute path":       "ABSOLUTE",
		link:                     "1767348000.000100",
		"nothing out of the way": "1767348000.000200",
	} {
		for part, origin := range map[string]ReceiptOrigin{
			"timestamp": {TeamID: "T1", ChannelID: "C1", TS: hostile},
			"channel":   {TeamID: "T1", ChannelID: hostile, TS: "1767348000.000300"},
			"team":      {TeamID: hostile, ChannelID: "C1", TS: "1767348000.000300"},
		} {
			t.Run(name+"/"+part, func(t *testing.T) {
				l := newRestartedLane(t, func(int, string, string) string { return "" })
				root := filepath.Dir(l.ingressDir)
				victim := filepath.Join(root, "victim.json")
				value := value
				if value == "ABSOLUTE" {
					value = filepath.Join(root, "victim")
				}
				for _, field := range []*string{&origin.TeamID, &origin.ChannelID, &origin.TS} {
					if *field == hostile {
						*field = value
					}
				}
				if err := os.WriteFile(victim, []byte(`{"a":"file of the user"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				outside := func() map[string]string {
					files := map[string]string{}
					if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
						if err != nil {
							return err
						}
						if path == l.ingressDir {
							return fs.SkipDir
						}
						if files[path] = d.Type().String(); d.Type().IsRegular() {
							data, err := os.ReadFile(path)
							files[path] += string(data)
							return err
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					return files
				}
				before := outside()

				raw, _ := json.Marshal(humanMessage("1767348000.000300", "line one"))
				r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusDelivered, ReceivedAt: l.clock.now()}
				if created, _, err := l.receipts.Admit(r); err != nil || !created {
					t.Fatalf("admit: %v %v", created, err)
				}
				path := l.receipts.pathForID(receiptID(origin))
				if filepath.Dir(path) != l.ingressDir {
					t.Fatalf("the receipt's path is %s, want it in %s", path, l.ingressDir)
				}
				if name == link {
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(victim, data, 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(victim, path); err != nil {
						t.Fatal(err)
					}
					before = outside()
				}

				refuse, given := leftBehind(noAnswer, nil)
				line := newOpenLane(t, refuse)
				kept := 0
				line.lane.durable, line.lane.onOpen = true, func(t mentionOnlyTarget) { kept++; l.gw.recordMentionOnlyOpen(origin, t) }
				in := line.line(answeredLine)
				o := line.first(in)
				given(line.gc, line.clock.now())
				line.mustBeOpen(t, "on its way out", line.goOn(o, in, 1, 30*time.Second))

				if after := outside(); !maps.Equal(before, after) {
					t.Errorf("outside the store:\nbefore %v\nafter  %v", before, after)
				}
				if kept == 0 {
					t.Error("the lane did not write the receipt again: this test shows nothing")
				}
				if name == link {
					if info, err := os.Lstat(path); err != nil || info.Mode()&fs.ModeSymlink == 0 {
						t.Errorf("the link at the receipt's path: %v, %v, want it left as it was", info, err)
					}
				} else if got, err := l.receipts.Get(origin); err != nil || got == nil || len(got.MentionOnlyPending) != 1 || got.MentionOnlyPending[0].TypedInto != "conversation-1" {
					t.Errorf("the receipt in its store: %+v, %v, want the conversation that has the line", got, err)
				}
			})
		}
	}
}
