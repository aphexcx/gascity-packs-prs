package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gchat-adapter/internal/ack"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/codecut"
	"gchat-adapter/internal/redact"
)

// TestChatOwnerCodeInATextNeverReachesTheReactionProvider: with the arrival
// reaction on, and its provider fed through the adapter's own setting
// (config.AckRedact, as config.Load wires it), a direct chat's text that
// carries a one-time code in a shape the cut finds (the table's rows: alone,
// inside a sentence, or split by formatting marks) reaches the provider with
// no four characters of the code in a row, and no log line carries it. The
// shapes the cut can miss, which owners.Cut names, and a code glued to a
// secret-shaped token, which config.AckRedact names, have no row. Inside a
// sentence the door gets no knock, so such a code would stay live. A row
// with no code reaches the provider as the secret redaction leaves it,
// unless the row says the cut takes it anyway (ordinary words with a code's
// shape). Each failure names its row, never the code.
func TestChatOwnerCodeInATextNeverReachesTheReactionProvider(t *testing.T) {
	var mu sync.Mutex
	var states []string
	jev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ State string }
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		mu.Lock()
		states = append(states, request.State)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"answers":{"ack":{"choice":"option_001"}}}`)
	}))
	t.Cleanup(jev.Close)
	cf := setupClaim(t, nil, false)
	cf.door.Answer(func(map[string]string) string { return `{"result":"not_live"}` })
	choice, err := ack.New(ack.Options{Mode: "jev", Key: "test-credential", Base: jev.URL, Catalog: ack.Catalog, Redact: config.AckRedact})
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan struct{}, 1)
	service := &ack.Service{Choice: choice, Dir: t.TempDir(), Send: func(context.Context, ack.Input, ack.Row) error {
		sent <- struct{}{}
		return nil
	}}
	cf.opts.Ack = service
	if cf.p, err = New(cf.opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Wait)
	for i, row := range codecut.Rows(t) {
		mu.Lock()
		states = nil
		mu.Unlock()
		knocks := len(cf.door.Requests())
		id := fmt.Sprintf("cut-%d", i)
		m := dmMessage(id, row.Text)
		m.CreateTime = time.Now().UTC().Format(time.RFC3339Nano)
		cf.deliver(t, id, "message.created", m)
		select {
		case <-sent:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the arrival reaction never came", row.Name)
		}
		service.Wait()
		mu.Lock()
		got := append([]string(nil), states...)
		mu.Unlock()
		if row.Code == "" {
			whole := len(got) == 1 && got[0] == redact.Text(row.Text)
			if whole == row.Cut {
				t.Errorf("%s: %d requests; the provider read the text whole=%v, want %v", row.Name, len(got), whole, !row.Cut)
			}
			continue
		}
		for _, state := range got {
			if codecut.Carries(state, row.Code) {
				t.Errorf("%s: the reaction provider read %s", row.Name, codecut.How(state, row.Code))
			}
		}
		// Words around the code still reach the provider: a cut that drops
		// the whole text would pass the rows above.
		if len(row.Kept) != 0 {
			if len(got) != 1 {
				t.Errorf("%s: %d requests, want 1 with the words around the code", row.Name, len(got))
			} else {
				for _, kept := range row.Kept {
					if !strings.Contains(got[0], kept) {
						t.Errorf("%s: the provider did not read the kept words %q", row.Name, kept)
					}
				}
			}
		}
		if codecut.Carries(cf.logs.String(), row.Code) {
			t.Errorf("%s: a log line carries %s", row.Name, codecut.How(cf.logs.String(), row.Code))
		}
		// Inside a sentence the knock leaves the message alone, so its code
		// stays live: the cut is all that keeps it in.
		if len(row.Kept) != 0 {
			for _, r := range cf.door.Requests()[knocks:] {
				if r["message"] == m.Name {
					t.Errorf("%s: the door was knocked for a code inside a sentence", row.Name)
				}
			}
		}
	}
}
