package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// roomReaders says who reads the room's own copy of a line now, by gc's ids of their
// sessions. nobody says that the room has no reader yet: gc can give it to its default
// seat with the next line. whole is false when gc did not say it of everybody.
//
// gc has no one answer for this. It lists the readers by the names they were registered
// under, mostly no ids, and finds the sessions only while it sends the copy. So there are
// two questions here: who is on the list, and whose each name is at that moment. The
// second goes out for all of them side by side, and no answer is kept for the next line: a
// name can move. The day gc answers it in one, only this function changes.
func roomReaders(cfg config, channel string) (ids []string, nobody, whole bool) {
	names, err := listedReaders(cfg, channel)
	if err != nil {
		return nil, false, false
	}
	recs, whole := sessionsOf(cfg, names, sessionIdentityAskTimeout)
	for _, name := range names {
		if rec, lives := recs[name]; lives && !slices.Contains(ids, rec.ID) {
			ids = append(ids, rec.ID)
		}
	}
	return ids, len(names) == 0, whole
}

// sessionsOf asks gc whose each name is, all of them side by side. A name that no live
// session has is left out. whole is false when gc was silent about one.
func sessionsOf(cfg config, names []string, wait time.Duration) (recs map[string]gcSessionIdentityRecord, whole bool) {
	answers := make([]sessionIdentityAnswer, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = askGCSessionIdentity(cfg, name, wait)
		}()
	}
	wg.Wait()
	recs, whole = map[string]gcSessionIdentityRecord{}, true
	for i, a := range answers {
		if whole = whole && !a.failed; a.found && a.rec.live() {
			recs[names[i]] = a.rec
		}
	}
	return recs, whole
}

// listedReaders are the names on gc's list of a room: its binding's, and those of the
// memberships that gc sends the room's lines by.
func listedReaders(cfg config, channel string) (names []string, err error) {
	add := func(name string) {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	var bound struct {
		Items []struct{ Status, SessionID, AgentName string }
	}
	room := url.Values{"scope_id": {cfg.cityName}, "provider": {cfg.provider}, "account_id": {cfg.accountID}, "conversation_id": {channel}, "kind": {"room"}}
	if err := getGCList(cfg, "/extmsg/bindings?"+room.Encode(), &bound); err != nil {
		return nil, err
	}
	for _, b := range bound.Items {
		if b.Status == "active" {
			add(b.SessionID)
			add(b.AgentName)
		}
	}
	page := url.Values{"label": {"gc:extmsg-membership"}, "limit": {"500"}}
	for {
		var members struct {
			Items []struct {
				Status   string            `json:"status"`
				Metadata map[string]string `json:"metadata"`
			} `json:"items"`
			Next    string `json:"next_cursor"`
			Partial bool   `json:"partial"`
		}
		if err := getGCList(cfg, "/beads?"+page.Encode(), &members); err != nil {
			return nil, err
		}
		if members.Partial {
			return nil, errors.New("gc's list of the memberships is not whole")
		}
		for _, m := range members.Items {
			account := m.Metadata["account_id"]
			if m.Status != "closed" && m.Metadata["conversation_id"] == channel && strings.EqualFold(m.Metadata["provider"], cfg.provider) && (account == "" || account == cfg.accountID) {
				add(m.Metadata["session_id"])
			}
		}
		if members.Next == "" || members.Next == page.Get("cursor") {
			return names, nil
		}
		page.Set("cursor", members.Next)
	}
}

// getGCList reads one list of gc's city API.
func getGCList(cfg config, path string, out any) error {
	client := &http.Client{Timeout: sessionIdentityAskTimeout}
	resp, err := client.Get(strings.TrimRight(cfg.gcAPIBase, "/") + "/v0/city/" + url.PathEscape(cfg.cityName) + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gc answered %s", resp.Status)
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 8<<20)).Decode(out); err != nil {
		return errors.Join(errors.New("gc's list cannot be read"), err)
	}
	return nil
}
