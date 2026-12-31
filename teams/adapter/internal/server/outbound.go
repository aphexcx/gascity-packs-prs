package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"teams-adapter/internal/config"
	"teams-adapter/internal/outbound"
	"teams-adapter/internal/token"
)

type conversation struct {
	Scope    string `json:"scope_id"`
	Provider string `json:"provider"`
	Account  string `json:"account_id"`
	Chat     string `json:"conversation_id"`
	Kind     string `json:"kind"`
}

type publishRequest struct {
	Session      string       `json:"session_id"`
	Conversation conversation `json:"conversation"`
	Chat         string       `json:"conversation_id"`
	ReplyTo      string       `json:"reply_to_message_id"`
	Text         string       `json:"text"`
	Key          string       `json:"idempotency_key"`
}

func routes(mux *http.ServeMux, city string, sender *outbound.Sender) {
	mux.HandleFunc("POST /commands/publish", func(w http.ResponseWriter, r *http.Request) {
		var p publishRequest
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			http.Error(w, "invalid Teams command", http.StatusBadRequest)
			return
		}
		respond(w, sender.Send(r.Context(), p.Chat, p.Text, p.Key, ""))
	})
	mux.HandleFunc("POST /publish", func(w http.ResponseWriter, r *http.Request) {
		var p publishRequest
		var result struct {
			outbound.Receipt
			Conversation conversation `json:"conversation"`
		}
		result.FailureKind = "permanent"
		if json.NewDecoder(r.Body).Decode(&p) == nil {
			c := p.Conversation
			result.Conversation = c
			if c.Provider == "teams" && c.Account != "" && c.Scope == city && (c.Kind == "room" || c.Kind == "dm") {
				if p.Key == "" {
					data, _ := json.Marshal([]any{p.Session, c, p.ReplyTo, p.Text})
					p.Key = fmt.Sprintf("derived-%x", sha256.Sum256(data))
				}
				// Chat messages are flat. ReplyTo identifies the turn for
				// deduplication only, never a thread or a quoted message.
				result.Receipt = sender.Send(r.Context(), c.Chat, p.Text, p.Key, c.Account)
			}
		}
		respond(w, result)
	})
}

type chatRequest struct {
	Chat   string            `json:"conversation_id"`
	People []outbound.Person `json:"people"`
	Name   string            `json:"name"`
	Group  bool              `json:"group"`
	Key    string            `json:"idempotency_key"`
}

func chatRoutes(mux *http.ServeMux, chats *outbound.Chats) {
	for verb, run := range map[string]func(context.Context, chatRequest) any{
		"members": func(ctx context.Context, p chatRequest) any { return chats.Members(ctx, p.Chat) },
		"start-chat": func(ctx context.Context, p chatRequest) any {
			return chats.Start(ctx, p.People, p.Group, p.Name, p.Key)
		},
		"add-member": func(ctx context.Context, p chatRequest) any { return chats.Add(ctx, p.Chat, p.People, p.Key) },
	} {
		mux.HandleFunc("POST /commands/"+verb, func(w http.ResponseWriter, r *http.Request) {
			var p chatRequest
			if json.NewDecoder(r.Body).Decode(&p) != nil {
				http.Error(w, "invalid Teams command", http.StatusBadRequest)
				return
			}
			respond(w, run(r.Context(), p))
		})
	}
}

// maxMessageLength is Microsoft's advice for one chat message. Its Teams
// limits page puts a chat post at about 100 KB and says to keep the message
// itself "within 80 KB to guarantee successful message delivery".
const maxMessageLength = 80_000

// capabilities is what this pack can do in a chat. gc refuses a registration
// that leaves a field out (HTTP 422). Its fields have no JSON names of their
// own, so they travel under their Go names.
type capabilities struct {
	SupportsChildConversations bool // a Teams chat is flat: no threads
	SupportsAttachments        bool // the pack sends text only
	MaxMessageLength           int
}

// replyLine stands under every message that gc hands to an agent. gc fills in
// the chat's id. Its {message_ts} is no item for --to: the reader gives gc the
// item with the version of the message behind it.
const replyLine = "Reply: gc teams reply-current --conversation-id {conversation_id} --body-file <file>"

// Register refreshes gc's in-memory registration after either process
// restarts. gc appends /publish to the private service proxy URL.
func Register(ctx context.Context, cfg config.Config, source *token.Source, sender *outbound.Sender, log *slog.Logger) {
	if cfg.APIBase == "" || cfg.CityName == "" {
		return
	}
	city := cfg.APIBase + "/v0/city/" + url.PathEscape(cfg.CityName)
	callback := city + "/svc/teams"
	if cfg.ServicePrefix != "" {
		callback = cfg.APIBase + "/" + cfg.ServicePrefix
	}
	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(body map[string]any) (int, error) {
		data, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, city+"/extmsg/adapters", bytes.NewReader(data))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GC-Request", "1")
		res, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return res.StatusCode, nil
	}
	delay := time.Second
	registered := false
	for ctx.Err() == nil {
		if source.Status().State == token.Ready {
			if id := sender.Account(ctx); id != "" {
				body := map[string]any{"provider": "teams", "account_id": id, "callback_url": callback,
					"capabilities": capabilities{MaxMessageLength: maxMessageLength}, "reply_instructions": replyLine}
				status, err := post(body)
				if status == http.StatusUnprocessableEntity || status == http.StatusBadRequest {
					// An older gc refuses a field that it does not know. It then
					// prints a line of its own, which the command takes too.
					delete(body, "reply_instructions")
					status, err = post(body)
				}
				if err == nil {
					if status/100 == 2 {
						if !registered {
							log.Info("teams adapter registered with gc", "reply_line", body["reply_instructions"] != nil)
						}
						registered = true
						delay = time.Minute
					} else {
						registered = false
						log.Warn("gc refused teams registration", "status", status)
					}
				} else if ctx.Err() == nil {
					registered = false
					log.Warn("teams registration could not reach gc")
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Minute)
	}
}
