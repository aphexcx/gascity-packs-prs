package ledger_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gchat-adapter/internal/ledger"
)

// gp-d23m: a direct chat's other person, as Google delivered the sender.
// Any disagreement between deliveries marks the record Mixed for good.
func TestDirectChatAnswerPeerRecord(t *testing.T) {
	teammate := ledger.DirectPeer{User: "users/1001", Type: "HUMAN", DomainID: "domain-a"}
	for _, row := range []struct {
		name string
		seen []ledger.DirectPeer
		want ledger.DirectPeer
	}{
		{"first", []ledger.DirectPeer{teammate}, teammate},
		{"same_again", []ledger.DirectPeer{teammate, teammate}, teammate},
		{"a_given_mixed_flag_is_ignored", []ledger.DirectPeer{{User: "users/1001", Type: "HUMAN", DomainID: "domain-a", Mixed: true}}, teammate},
		{"another_sender", []ledger.DirectPeer{teammate, {User: "users/1002", Type: "HUMAN", DomainID: "domain-a"}}, ledger.DirectPeer{User: "users/1001", Mixed: true}},
		{"another_domain", []ledger.DirectPeer{teammate, {User: "users/1001", Type: "HUMAN", DomainID: "domain-b"}}, ledger.DirectPeer{User: "users/1001", Mixed: true}},
		{"a_field_missing", []ledger.DirectPeer{teammate, {User: "users/1001", Type: "HUMAN"}}, ledger.DirectPeer{User: "users/1001", Mixed: true}},
		{"mixed_stays_mixed", []ledger.DirectPeer{teammate, {User: "users/1002"}, teammate}, ledger.DirectPeer{User: "users/1001", Mixed: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := &ledger.SpaceState{Kind: "dm"}
			for _, p := range row.seen {
				old := s.DirectPeer
				var before ledger.DirectPeer
				if old != nil {
					before = *old
				}
				s.NoteDirectPeer(p)
				if old != nil && *old != before {
					t.Fatal("the record was edited in place")
				}
			}
			if s.DirectPeer == nil || *s.DirectPeer != row.want {
				t.Fatalf("got %+v, want %+v", s.DirectPeer, row.want)
			}
		})
	}
}

// The record is a pointed-to record: a clone owns its copy, and the state
// file keeps it under direct_peer and leaves the key out when there is none.
func TestDirectChatAnswerPeerCloneAndFile(t *testing.T) {
	l := ledger.New()
	l.Spaces["spaces/AAA"] = &ledger.SpaceState{Kind: "dm"}
	l.Spaces["spaces/AAA"].NoteDirectPeer(ledger.DirectPeer{User: "users/1001", Type: "HUMAN", DomainID: "domain-a"})
	l.Spaces["spaces/room"] = &ledger.SpaceState{Kind: "room"}
	copied := l.Clone()
	if !reflect.DeepEqual(l, copied) {
		t.Fatal("clone changed ledger contents")
	}
	copied.Spaces["spaces/AAA"].DirectPeer.DomainID = "changed"
	if l.Spaces["spaces/AAA"].DirectPeer.DomainID != "domain-a" {
		t.Fatal("the clone shares the peer record")
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := l.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := ledger.Load(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Spaces["spaces/AAA"].DirectPeer, l.Spaces["spaces/AAA"].DirectPeer) {
		t.Fatalf("round trip: %+v", loaded.Spaces["spaces/AAA"].DirectPeer)
	}
	b, err := json.Marshal(l.Spaces)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"direct_peer":{"user":"users/1001","type":"HUMAN","domain_id":"domain-a"}`) || strings.Count(string(b), "direct_peer") != 1 {
		t.Fatalf("state file spaces: %s", b)
	}
}
