package inbound

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	post   = "POST /v0/city/test/extmsg/inbound"
	ack    = "POST /v1/inbox/ack"
	create = "POST /v1.0/subscriptions"
	renew  = "PATCH /v1.0/subscriptions/sub"
	list   = "GET /v1.0/me/chats"
	read   = "GET /v1.0/chats/" + chat + "/messages"
)

func TestDeliveryAndRestart(t *testing.T) {
	f := setup(t)
	if f.sub["resource"] != "/users/self/chats/getAllMessages" || f.sub["changeType"] != "created,updated,deleted" || f.sub["includeResourceData"] != true || f.sub["notificationUrl"] != "https://ingress.invalid/notifications" || f.sub["lifecycleNotificationUrl"] != "https://ingress.invalid/lifecycle" {
		t.Fatal("subscription shape")
	}
	expires, err := time.Parse(time.RFC3339, f.sub["expirationDateTime"].(string))
	must(t, err)
	if !expires.After(f.now) || expires.Sub(f.now) >= 24*time.Hour {
		t.Fatal("rich subscription lifetime")
	}
	for _, p := range []string{f.cfg.Credential, filepath.Join(filepath.Dir(f.cfg.StateFile), "inbound.json")} {
		info, err := os.Stat(p)
		must(t, err)
		if info.Mode().Perm() != 0600 {
			t.Error("state must be private")
		}
	}
	f.notice(1, f.message("42"), "created")
	f.fail = post
	if f.r.cycle(t.Context()) == nil || slices.Contains(f.events, ack) {
		t.Fatal("acked before gc answered")
	}
	f.fail = ack
	if f.r.cycle(t.Context()) == nil || len(f.sent) != 1 || len(f.rows) != 1 {
		t.Fatal("expected a durable handoff before failed ack")
	}
	got := f.sent[0]
	c := got["conversation"].(object)
	if c["provider"] != "teams" || c["conversation_id"] != chat || c["scope_id"] != "test" || got["dedup_key"] == "" {
		t.Fatal("bad envelope")
	}
	if got["text"] != "[from: Test member <teams:local/member> | external | item teams:"+chat+"/42]\nprivate & link: https://example.invalid/" {
		t.Error("wrong frame or HTML")
	}
	f.restart()
	f.fail = ""
	f.poll()
	if len(f.sent) != 1 || len(f.rows) != 0 {
		t.Error("replayed durable delivery")
	}
	s := f.r.Status()
	if !s.Enrolled || s.LastAck.IsZero() || s.LastNotice.IsZero() || s.Expires.IsZero() || s.Dropped != 7 {
		t.Error("incomplete inbound status")
	}
}

func TestRejectBeforeDelivery(t *testing.T) {
	for _, name := range []string{"state", "aud", "iss", "exp", "appid", "signature", "missing", "mac", "resource"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			item := f.notice(1, f.message("42"), "created")
			collection := f.rows[0]["payload"].(object)
			switch name {
			case "state":
				item["clientState"] = "wrong"
			case "resource":
				item["resource"] = "chats('other')/messages('42')"
			case "mac":
				item["encryptedContent"].(object)["dataSignature"] = "AAAA"
			case "missing":
				delete(collection, "validationTokens")
			case "signature":
				collection["validationTokens"] = []string{f.jwt(nil), f.jwt(nil) + "abc"}
			default:
				var wrong any = "wrong"
				if name == "exp" {
					wrong = f.now.Add(-time.Second).Unix()
				}
				collection["validationTokens"] = []string{f.jwt(nil), f.jwt(object{name: wrong})}
			}
			f.events = nil
			f.poll()
			if len(f.rows) != 0 || len(f.sent) != 0 || slices.Contains(f.events, read) || f.r.Status().Rejected != 1 {
				t.Fatal("bad drop or ack")
			}
			logs := f.log.String()
			if !strings.Contains(logs, "reason") || strings.Contains(logs, "private") || strings.Contains(logs, f.sub["clientState"].(string)) {
				t.Error("missing or unsafe log")
			}
		})
	}
}

func TestFrames(t *testing.T) {
	f := setup(t)
	owners, _ := json.Marshal(object{"owners": []object{{"tenantId": "local", "userId": "owner-id"}}})
	must(t, os.WriteFile(f.cfg.Owners, owners, 0600))
	f.r.isRoot = func(fs.FileInfo) bool { return true }
	for i, tc := range []struct{ id, tenant, role, kind, want string }{
		{"owner-id", "local", "member", "aadUser", "owner"},
		{"member", "local", "member", "aadUser", "organization"},
		{"guest", "local", "guest", "aadUser", "external"},
		{"owner-id", "away", "member", "aadUser", "external"},
		{"bot", "local", "member", "application", "external"},
		{"anonymous", "local", "member", "anonymousGuest", "external"},
		{"unreadable", "local", "member", "aadUser", "external"},
		{"self", "local", "member", "aadUser", ""},
		{"event", "local", "member", "systemEventMessage", ""},
	} {
		m := f.message(string(rune('a' + i)))
		who := object{"id": tc.id, "displayName": "same name", "tenantId": tc.tenant, "userIdentityType": tc.kind}
		m["from"] = object{"user": who}
		if tc.kind == "application" {
			m["from"] = object{"application": who}
		}
		if tc.kind == "systemEventMessage" {
			m["messageType"] = tc.kind
		}
		f.members = []object{{"userId": tc.id, "tenantId": tc.tenant, "roles": []string{tc.role}, "email": "member@example.invalid"}}
		if tc.id == "unreadable" {
			f.fail = "GET /v1.0/chats/" + chat + "/members"
		} else {
			f.fail = ""
		}
		f.sent = nil
		f.notice(i+1, m, "created")
		f.poll()
		if tc.want == "" {
			if len(f.sent) != 0 {
				t.Error("forwarded ignored message")
			}
			continue
		}
		if len(f.sent) != 1 || !strings.Contains(f.sent[0]["text"].(string), " | "+tc.want+" | item teams:") {
			t.Errorf("wrong sender class at %d", i)
		}
		if tc.want == "owner" && !strings.Contains(f.sent[0]["text"].(string), "<member@example.invalid>") {
			t.Error("lost member email")
		}
	}
}

func TestF1EditsDeleteAndBytePaging(t *testing.T) {
	f := setup(t)
	f.events = nil
	m := f.message("42")
	m["attachments"] = []object{{"name": "file.txt"}}
	m["reactions"] = []object{{"reactionType": "like"}}
	f.notice(1, m, "updated")
	m["lastModifiedDateTime"] = f.now.Add(time.Second).Format(time.RFC3339)
	f.notice(2, m, "updated")
	f.notice(3, m, "updated")
	m["lastModifiedDateTime"] = f.now.Add(2 * time.Second).Format(time.RFC3339)
	f.notice(4, m, "deleted")
	f.poll()
	if len(f.rows) != 0 || len(f.sent) != 3 || f.sent[0]["dedup_key"] == f.sent[1]["dedup_key"] {
		t.Fatal("lost or repeated edit")
	}
	for _, s := range []string{"edited: ", "file.txt", "like"} {
		if !strings.Contains(f.sent[0]["text"].(string), s) {
			t.Error("missing edit detail")
		}
	}
	if !strings.HasSuffix(f.sent[2]["text"].(string), "\ndeleted") {
		t.Error("bad delete")
	}
	var pages, reads int
	for _, event := range f.events {
		if event == "GET /v1/inbox" {
			pages++
		}
		if event == read {
			reads++
		}
	}
	if pages != 5 || reads != 1 {
		t.Errorf("got %d pages and %d chat reads", pages, reads)
	}
}

func TestF2QuietAndActiveGaps(t *testing.T) {
	f := setup(t)
	f.events = nil
	f.now = f.now.Add(10 * time.Minute)
	f.messages = []object{f.message("lost")}
	f.now = f.now.Add(time.Minute)
	f.notice(1, f.message("later"), "created")
	f.poll()
	if len(f.sent) != 2 || !strings.Contains(f.sent[0]["text"].(string), "/lost]") {
		t.Fatal("short drop window not filled in order")
	}
	if slices.Contains(f.events, list) {
		t.Fatal("premature daily poll")
	}
	for range 6 {
		f.now = f.now.Add(4 * time.Hour)
		f.poll()
	}
	f.restart()
	f.poll()
	n := 0
	for _, e := range f.events {
		if e == list {
			n++
		}
	}
	if n != 1 {
		t.Errorf("daily scans %d", n)
	}
	f.now = f.now.Add(5 * time.Hour)
	f.events = nil
	f.poll()
	if !slices.Contains(f.events, list) {
		t.Fatal("did not catch up after outage")
	}
}

func TestF3RetiredCertificate(t *testing.T) {
	f := setup(t)
	f.single = f.message("42")
	item := f.notice(1, f.single, "created")
	item["encryptedContent"].(object)["encryptionCertificateId"] = "retired"
	f.fail = read + "/42"
	if f.r.cycle(t.Context()) == nil || len(f.rows) != 1 || len(f.sent) != 0 {
		t.Fatal("lost unread row")
	}
	f.fail = ""
	f.events = nil
	f.poll()
	if len(f.sent) != 1 || len(f.rows) != 0 || slices.Index(f.events, read+"/42") < 0 || slices.Index(f.events, read+"/42") > slices.Index(f.events, ack) {
		t.Fatal("did not recover by resource before ack")
	}
}

func TestF5RenewAndLifecycleFirst(t *testing.T) {
	f := setup(t)
	f.events = nil
	f.now = f.now.Add(22 * time.Hour)
	f.poll()
	if !slices.Contains(f.events, renew) || slices.Contains(f.events, create) {
		t.Fatal("renew by PATCH only")
	}
	f.events = nil
	f.notice(1, f.message("42"), "created")
	f.lifecycle(2, "reauthorizationRequired")
	f.poll()
	if slices.Index(f.events, renew) < 0 || slices.Index(f.events, renew) > slices.Index(f.events, post) {
		t.Fatal("lifecycle was not first")
	}
	f.events = nil
	old := f.sub["clientState"]
	f.lifecycle(3, "subscriptionRemoved")
	f.poll()
	if slices.Index(f.events, create) < 0 || slices.Index(f.events, list) < slices.Index(f.events, create) {
		t.Fatal("missing replacement and catch-up")
	}
	if len(f.hashes) != 2 || old == f.sub["clientState"] {
		t.Fatal("missing hash overlap")
	}
	f.now = f.now.Add(4 * time.Hour)
	f.poll()
	if len(f.hashes) != 1 {
		t.Fatal("retired hash still registered")
	}
}
