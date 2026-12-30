package inbound

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// event is a chat's own event as Microsoft's page gives it, there for a chat
// that was renamed: once for a request without a Prefer header and once with
// "include-unknown-enum-members" (learn.microsoft.com/graph/api/chat-list-messages,
// examples 1 and 2, read on 2026-12-30). Only the type differs. The ids and
// the time are the test's own.
func (f *fixture) event(id, messageType string) object {
	return object{"chatId": chat, "id": id, "etag": id, "messageType": messageType, "from": nil,
		"lastModifiedDateTime": f.now.Format(time.RFC3339Nano), "lastEditedDateTime": nil, "deletedDateTime": nil,
		"body":        object{"contentType": "html", "content": "<systemEventMessage/>"},
		"attachments": []object{}, "mentions": []object{}, "reactions": []object{},
		"eventDetail": object{"@odata.type": "#microsoft.graph.chatRenamedEventMessageDetail", "chatId": chat, "chatDisplayName": "Graph Members",
			"initiator": object{"application": nil, "device": nil, "user": object{"id": "member", "displayName": nil, "userIdentityType": "aadUser"}}}}
}

// Both forms, from the chat's history, by a notice and by both. gc gets
// nothing, nothing counts as lost, and the event is seen once.
func TestAnEventOfTheChatIsNoMessage(t *testing.T) {
	for _, form := range []string{"unknownFutureValue", "systemEventMessage", "message"} {
		for _, way := range []string{"history", "notice", "both"} {
			t.Run(form+" by "+way, func(t *testing.T) {
				t.Parallel()
				f := setup(t)
				f.now = f.now.Add(time.Second)
				event := f.event("1", form)
				if way != "notice" {
					f.messages = append(f.messages, event)
					f.r.s.Gap = true // read the history without a notice
				}
				if way != "history" {
					f.notice(1, event, "created")
				}
				f.poll()
				f.restart()
				f.r.s.Gap = true
				f.poll()
				if st := f.r.Status(); len(f.sent) != 0 || len(f.rows) != 0 || st.Rejected != 0 || st.NotHearing != "" {
					t.Errorf("gc got %v; %d rows wait, %d dropped, %q", f.sent, len(f.rows), st.Rejected, st.NotHearing)
				}
				if n := f.r.s.Drops["system event"]; n != 1 {
					t.Errorf("seen %d times: %v", n, f.r.s.Drops)
				}
			})
		}
	}
}

// The two real names say it without the detail too, as before.
func TestTheRealNamesAreEnough(t *testing.T) {
	for _, form := range []string{"systemEventMessage", "chatEvent"} {
		f := setup(t)
		event := f.event("1", form)
		delete(event, "eventDetail")
		f.notice(1, event, "created")
		f.poll()
		if len(f.sent) != 0 || f.r.s.Drops["system event"] != 1 {
			t.Errorf("%s: gc got %v, drops %v", form, f.sent, f.r.s.Drops)
		}
	}
}

// Without those names, whatever does not carry the detail of an event is
// handed on, whether or not Microsoft names a sender.
func TestAMessageWithoutTheDetailIsHandedOn(t *testing.T) {
	user := object{"user": object{"id": "member", "displayName": "Test member", "tenantId": ours, "userIdentityType": "aadUser"}}
	for name, tc := range map[string]struct {
		messageType string
		from        any
		detail      any // absent when it is "absent"
		want        string
	}{
		"a person":                           {"message", user, nil, "[from: Test member <"},
		"a type that is not known yet":       {"unknownFutureValue", user, nil, "[from: Test member <"},
		"no detail at all":                   {"unknownFutureValue", user, "absent", "[from: Test member <"},
		"neither a known type nor a sender":  {"unknownFutureValue", nil, nil, "[from: unknown <"},
		"a person who is deleted":            {"message", nil, nil, "[from: unknown <"},
		"an application":                     {"message", object{"application": object{"id": "bot", "displayName": "Test app"}}, nil, "[from: Test app <"},
		"an application, no type that helps": {"unknownFutureValue", object{"application": object{"id": "bot", "displayName": "Test app"}}, nil, "[from: Test app <"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			m := f.message("1")
			m["messageType"], m["from"], m["eventDetail"] = tc.messageType, tc.from, tc.detail
			if tc.detail == "absent" {
				delete(m, "eventDetail")
			}
			f.notice(1, m, "created")
			f.poll()
			if len(f.sent) != 1 || !strings.HasPrefix(f.sent[0]["text"].(string), tc.want) || !strings.Contains(f.sent[0]["text"].(string), "private & link") {
				t.Errorf("gc got %v, want a text that begins with %q", f.sent, tc.want)
			}
		})
	}
}

// An event that is newer than a message does not carry the place of the next
// read past it: neither when gc holds the message, nor when gc takes it and
// says only later that it could not put it down.
func TestAnEventDoesNotHideAMessage(t *testing.T) {
	for name, first := range map[string]object{
		"held at once": ended("held", member1("held", 0)),
		"held later":   {"status": "pending", "receipt_id": "receipt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.now = f.now.Add(time.Second)
			line := f.message("1")
			f.now = f.now.Add(time.Second)
			f.messages = append(f.messages, line, f.event("2", "unknownFutureValue"))
			f.r.s.Gap = true // no notice holds them: only the place of the next read brings the message back
			f.delivery, f.receipt = first, object{"state": "pending"}
			f.poll()
			f.receipt = concluded(ended("held", member1("held", 0)))
			f.poll()
			tried := len(f.sent)
			f.delivery, f.receipt = nil, nil
			f.restart()
			f.poll()
			f.poll()
			if got := f.texts(); len(f.sent) != tried+1 || !slices.Contains(got, "1") || slices.Contains(got, "2") {
				t.Errorf("gc was tried %d times before and %d times in all, with %v", tried, len(f.sent), got)
			}
			if f.r.s.Drops["system event"] != 1 || len(f.r.s.Kept) != 0 {
				t.Errorf("drops %v, kept %v", f.r.s.Drops, f.r.s.Kept)
			}
		})
	}
}
