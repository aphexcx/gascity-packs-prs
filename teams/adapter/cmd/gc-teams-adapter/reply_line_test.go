package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The two kinds of chat ids that Microsoft gives out: a group's and a pair's.
var replyChats = []string{chat, "19:example-member-a_example-member-b@unq.gbl.spaces"}

// shell runs a line as somebody types it, letter by letter. The gc on its PATH
// finds the pack's command, as the real one does.
func (b *box) shell(line string) (string, error) {
	bin := b.t.TempDir()
	gc := "#!/bin/sh\n[ \"$1\" = teams ] || exit 64\nverb=$2\nshift 2\nexec sh \"$GC_PACK_DIR/commands/$verb.sh\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gc"), []byte(gc), 0700); err != nil {
		b.t.Fatal(err)
	}
	pack, _ := filepath.Abs("../../..")
	cmd := exec.Command("sh", "-c", line)
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "GC_CITY_NAME=test", "GC_API_BASE_URL=" + b.proxy.URL, "GC_PACK_DIR=" + pack}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// posts is a Graph that keeps what is sent to it, as "path text".
type posts struct {
	mu  sync.Mutex
	all []string
}

func (p *posts) graph(w http.ResponseWriter, r *http.Request) {
	if emptyChat(w, r) {
		return
	}
	var msg map[string]map[string]string
	_ = json.NewDecoder(r.Body).Decode(&msg)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all = append(p.all, r.URL.Path+" "+msg["body"]["content"])
	created(w, fmt.Sprint(len(p.all)))
}

// answers checks that the line sends one message, into that chat.
func (p *posts) answers(b *box, line, to string) {
	b.t.Helper()
	file := filepath.Join(b.t.TempDir(), "answer")
	if err := os.WriteFile(file, []byte("private text"), 0600); err != nil {
		b.t.Fatal(err)
	}
	line = strings.NewReplacer("<path>", file, "<file>", file).Replace(line)
	p.mu.Lock()
	p.all = nil
	p.mu.Unlock()
	out, err := b.shell(line)
	p.mu.Lock()
	defer p.mu.Unlock()
	if want := []string{"/v1.0/chats/" + to + "/messages private text"}; err != nil || !slices.Equal(p.all, want) {
		b.t.Errorf("%s\n%v %s\nsent %q, want %q", line, err, out, p.all, want)
	}
}

// gc prints this under a message of an adapter that registers no line of its
// own (internal/api/handler_extmsg.go, formatExtmsgNotifyReminder, at 72198b6e).
func TestGCsGeneralReplyLineAnswersInTheChat(t *testing.T) {
	var p posts
	b := startBox(t, p.graph)
	for _, id := range replyChats {
		p.answers(b, fmt.Sprintf("  gc %s reply-current --conversation-id %s --body-file <path>\n", "teams", id), id)
	}
}

func registration(b *box) map[string]any {
	b.t.Helper()
	select {
	case reg := <-b.registered:
		return reg
	case <-time.After(10 * time.Second):
		b.t.Fatal("no registration")
		return nil
	}
}

func TestTheRegisteredReplyLineAnswersInTheChat(t *testing.T) {
	var p posts
	b := startBox(t, p.graph)
	line, _ := registration(b)["reply_instructions"].(string)
	command, ok := strings.CutPrefix(line, "Reply: ")
	if !ok || strings.ContainsAny(line, "\n[]") {
		t.Fatalf("the registration carries %q, want one line", line)
	}
	for _, id := range replyChats {
		// gc's four placeholders (internal/extmsg/types.go,
		// ReplyInstructionsProvider), with the message's id as the reader gives
		// it to gc: the item and its version.
		message := "teams:" + id + "/123#2030-01-02T03:04:05.678Z"
		filled := strings.NewReplacer("{conversation_id}", id, "{message_ts}", message,
			"{thread_ts}", message, "{handle}", "mayor").Replace(command)
		if strings.ContainsAny(filled, "{}") {
			t.Fatalf("gc does not fill %q", filled)
		}
		p.answers(b, filled, id)
	}
}

// gc's schema admits no field that it does not know, and gc knows this one
// since 2026-10-12.
func TestAnOlderGCRegistersWithoutTheReplyLine(t *testing.T) {
	b := startBox(t, func(http.ResponseWriter, *http.Request) {})
	want := registration(b)
	against := func(field string) {
		b.stop()
		for len(b.registered) > 0 {
			<-b.registered
		}
		b.refuses.Store(field)
		b.start()
	}
	against("reply_instructions")
	got := registration(b)
	delete(want, "reply_instructions")
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("registered %v, want %v", got, want)
	}
	if b.logs.contains("gc refused teams registration") {
		t.Error("a registration that gc took is logged as refused")
	}
	// Any other refusal stays one.
	against("provider")
	eventually(t, "a logged refusal", func() bool { return b.logs.contains("gc refused teams registration") })
	if len(b.registered) != 0 {
		t.Error("gc registered what it refused")
	}
}
