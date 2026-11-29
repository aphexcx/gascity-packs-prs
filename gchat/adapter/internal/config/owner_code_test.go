package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/ack"
	"gchat-adapter/internal/fakes/codecut"
	"gchat-adapter/internal/redact"
)

// TestChatOwnerCodesNeverReachTheReactionProvider: a message whose text reads
// as a one-time code (the owner page's 12 characters, or the 10 of a join's
// or a removal's approval) is never sent to the reaction provider; any
// other text still is.
func TestChatOwnerCodesNeverReachTheReactionProvider(t *testing.T) {
	var asked atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	choice, err := ack.New(ack.Options{Mode: "jev", Key: "example-key", Base: srv.URL, Catalog: ack.Catalog, Redact: AckRedact})
	if err != nil {
		t.Fatal(err)
	}
	// The join's check makes letters upper case by Unicode, so a letter whose
	// upper case is one of the alphabet's reads as it does there.
	for i, text := range []string{"ABCD-EFGH-JKLM", "abcd efgh jklm", " ABCDEFGHJKLM\n", "ABCDEFGHJK", "abcdefghjk", "abcdefghj\u017f"} {
		before := asked.Load()
		if row, _ := choice.Choose(context.Background(), text, time.Now()); row != ack.Default || asked.Load() != before {
			t.Fatalf("row %d reached the provider (reaction %v)", i, row)
		}
	}
	before := asked.Load()
	choice.Choose(context.Background(), "status of the order?", time.Now())
	if asked.Load() != before+1 {
		t.Fatal("ordinary text did not reach the provider: the fake proves nothing")
	}
}

// TestChatOwnerCodeInATextNeverReachesTheReactionProviderFromTheSetting: with
// ACK_REACTION=jev in the settings, the provider Load wires reads no four
// characters in a row of a one-time code in a shape the cut finds, whether
// the code is alone, inside a sentence or split by formatting marks (the
// table's rows; the shapes owners.Cut can miss, and a code glued to a
// secret-shaped token, which config.AckRedact names, have none). A row with no
// code reaches it as the secret redaction leaves it, unless the row says
// the cut takes it anyway (ordinary words with a code's shape). Each
// failure names its row, never the code.
func TestChatOwnerCodeInATextNeverReachesTheReactionProviderFromTheSetting(t *testing.T) {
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
	env, _, dir := configFixture(t)
	for _, key := range []string{"ACK_REACTION", "ACK_SCOPE", "JEV_API_KEY", "JEV_API_BASE_URL", "JEV_MODEL"} {
		t.Setenv(key, "")
	}
	body, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, env, string(body)+"ACK_REACTION=jev\nJEV_API_KEY=test-credential\nJEV_API_BASE_URL="+jev.URL+"\n")
	c, err := Load(env, "", dir)
	if err != nil {
		t.Fatal(err)
	}
	choice, err := ack.New(c.Acknowledgement)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range codecut.Rows(t) {
		mu.Lock()
		states = nil
		mu.Unlock()
		choice.Choose(context.Background(), row.Text, time.Now())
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
	}
}
