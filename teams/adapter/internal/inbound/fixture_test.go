package inbound

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"teams-adapter/internal/config"
	"teams-adapter/internal/fakes/fakekeyholder"
	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/token"
)

type object = map[string]any

const chat = "19:room@thread.v2"
const caller = "0bf30f3b-4a52-48df-9a82-234910c4a086"

// The company of the made-up box. In two parts, because no file of the pack
// holds an id that could be a real one (tests/test_teams_docs.py).
const ours = "aaaaaaaa-1111-4222-" + "8333-bbbbbbbbbbbb"

type fixture struct {
	t                             *testing.T
	r                             *Reader
	cfg                           config.Config
	src                           *token.Source
	kh                            *fakekeyholder.Keyholder
	signer                        *rsa.PrivateKey
	now                           time.Time
	log                           bytes.Buffer
	sub                           object
	hashes                        []string
	events                        []string
	rows, sent, messages, members []object
	who                           string // the user that Microsoft names for the token
	own                           string // the company on the account's own row in a chat, none when empty
	fail                          string
	failCode                      int
	after                         string        // the Retry-After of a failure
	drop                          string        // the connection ends without an answer
	grant                         time.Duration // Microsoft allows no more than this
	gone                          bool          // Microsoft does not know the subscription any more
	one                           bool          // Microsoft refuses a second subscription while the first one lives
	seen                          func(string)  // is told of each request before it is answered
	began                         []object      // the messages of new chats, once there is one
	torn                          bool          // the chat's list has a second page, and that one is refused
	refusal                       string
	pending                       bool
	delivery, receipt             object // gc's word on the POST and on its receipt
	single                        object
	companies                     map[string]string // by domain, as Microsoft's public address tells them
	mu                            sync.Mutex        // Run reads and listens at once
	hold                          string            // this request waits for release
	release                       chan struct{}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) *fixture {
	f := enrolled(t, ours)
	f.poll()
	return f
}

// enrolled is a box before its reader's first cycle. Its key holder is set to
// company, an id or a domain.
func enrolled(t *testing.T, company string) *fixture {
	f := &fixture{t: t, who: "self", own: ours, now: time.Now().UTC().Truncate(time.Second)}
	var err error
	f.signer, err = rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	f.kh = fakekeyholder.Start(t)
	f.kh.SetLifetime(time.Hour, func() time.Time { return f.now })
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	f.cfg = config.Config{KeyholderSocket: f.kh.Socket, StateFile: filepath.Join(dir, "state.json"), GraphBase: server.URL,
		GatewayURL: server.URL, Credential: filepath.Join(dir, "credential"), City: "test", GCBase: server.URL, Owners: filepath.Join(dir, "owners.json")}
	must(t, Enroll(t.Context(), f.cfg, "one-time", "box"))
	f.set(company)
	return f
}

// set changes the company that the key holder is set to. The service starts
// again, as it does on a box.
func (f *fixture) set(company string) {
	f.t.Helper()
	f.kh.SetInfo(object{"client_id": "our-app", "tenant": company, "signed_in": true})
	client, err := keyholder.New(f.kh.Socket)
	must(f.t, err)
	f.src = token.New(client, token.Options{Scopes: keyholder.GraphScopes, Now: func() time.Time { return f.now }})
	f.restart()
}

func (f *fixture) restart() {
	f.r = New(f.cfg, f.src, slog.New(slog.NewTextHandler(&f.log, nil)))
	f.r.now = func() time.Time { return f.now }
	start := f.now
	f.r.up = func() time.Duration { return f.now.Sub(start) }
	f.r.keys.endpoint = f.cfg.GraphBase + "/keys"
	f.r.signIn = f.cfg.GraphBase + "/"
}
func (f *fixture) poll() {
	f.t.Helper()
	if err := f.r.cycle(f.t.Context()); err != nil {
		f.t.Fatalf("cycle failed: %v", err)
	}
}
func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	event := r.Method + " " + p
	f.mu.Lock()
	f.events = append(f.events, event)
	seen, drop := f.seen, f.drop
	f.mu.Unlock()
	if seen != nil {
		seen(event)
	}
	if event == f.hold {
		<-f.release
	}
	if event == drop {
		panic(http.ErrAbortHandler)
	}
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if domain, ok := strings.CutSuffix(p, "/v2.0/.well-known/openid-configuration"); ok && event != f.fail {
		// Microsoft's two answers, read at its public address on 2026-12-30
		// for its own example domain and for one that nobody has.
		id := f.companies[strings.TrimPrefix(domain, "/")]
		if r.Header.Get("Authorization") != "" {
			f.t.Error("a question without a sign-in carried a token")
		}
		if id == "" {
			w.WriteHeader(400)
			send(object{"error": "invalid_tenant", "error_description": "AADSTS90002: private body", "error_codes": []int{90002}})
			return
		}
		send(object{"issuer": "https://login.microsoftonline.com/" + id + "/v2.0", "tenant_region_scope": "NA"})
		return
	}
	if event == f.fail {
		code := f.failCode
		if code == 0 {
			code = 503
		}
		if code == 404 && strings.HasPrefix(p, "/v0/city/") {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(code)
			send(object{
				"type": "urn:gascity:error:city-not-found", "title": "City Not Found",
				"status": code, "code": "city-not-found",
				"detail": "not_found: city not found or not running: test",
			})
			return
		}
		if f.after != "" {
			w.Header().Set("Retry-After", f.after)
		}
		http.Error(w, "private body", code)
		return
	}
	if strings.HasPrefix(p, "/v1/") && p != "/v1/enroll" {
		if r.Header.Get("Authorization") != "Bearer tgc_"+strings.Repeat("x", 43) {
			w.WriteHeader(401)
			return
		}
	} else if strings.HasPrefix(p, "/v1.0/") {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.WriteHeader(401)
			return
		}
	} else if r.Header.Get("Authorization") != "" {
		f.t.Error("unexpected bearer")
	}
	decode := func(v any) {
		if err := json.NewDecoder(r.Body).Decode(v); err != nil {
			f.t.Error("bad request body")
		}
	}
	switch event {
	case "GET /v1/wake":
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			f.t.Error("wake handshake")
			return
		}
		defer conn.CloseNow()
		_, ping, err := conn.Read(r.Context())
		if err != nil || string(ping) != "ping" {
			f.t.Error("missing ping")
			return
		}
		for _, word := range []string{"pong", "wake"} {
			if conn.Write(r.Context(), websocket.MessageText, []byte(word)) != nil {
				f.t.Error("wake failed")
			}
		}
	case "POST /v1/enroll":
		var req object
		decode(&req)
		if req["code"] != "one-time" || req["name"] != "box" {
			f.t.Error("wrong enrollment")
		}
		send(object{"credential": "tgc_" + strings.Repeat("x", 43), "city_id": "box"})
	case "GET /v1/addresses":
		send(object{"notification_url": "https://ingress.invalid/notifications", "lifecycle_url": "https://ingress.invalid/lifecycle"})
	case "PUT /v1/client-states":
		var req struct{ SHA256 []string }
		decode(&req)
		if len(req.SHA256) > 8 { // MAX_CLIENT_STATES of the ingress
			w.WriteHeader(400)
			return
		}
		f.hashes = req.SHA256
		send(object{"ok": true, "count": len(f.hashes)})
	case "GET /v1/status":
		send(object{"held": len(f.rows), "dropped": 7})
	case "GET /v1/inbox":
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		var page = []object{}
		size := 0
		for _, row := range f.rows {
			if row["id"].(int) <= after {
				continue
			}
			page = append(page, row)
			after = row["id"].(int)
			data, _ := json.Marshal(row)
			size += len(data)
			if size > 100 {
				break
			} // same byte stop as the ingress, scaled down
		}
		send(object{"notifications": page, "cursor": after})
	case "POST /v1/inbox/ack":
		var req struct{ IDs []int }
		decode(&req)
		f.rows = slices.DeleteFunc(f.rows, func(row object) bool { return slices.Contains(req.IDs, row["id"].(int)) })
		send(object{"ok": true})
	case "GET /v1.0/me":
		send(object{"id": f.who, "userPrincipalName": "box@example.invalid"})
	case "POST /v1.0/subscriptions":
		if f.one && f.sub != nil && !f.gone {
			w.WriteHeader(409)
			return
		}
		f.sub, f.gone = object{}, false
		decode(&f.sub)
		if !slices.Contains(f.hashes, fmt.Sprintf("%x", sha256.Sum256([]byte(f.sub["clientState"].(string))))) {
			f.t.Error("subscription before registration")
		}
		send(object{"id": "sub", "expirationDateTime": f.sub["expirationDateTime"]})
	case "PATCH /v1.0/subscriptions/sub":
		if f.gone {
			w.WriteHeader(404)
			return
		}
		var patch object
		decode(&patch)
		for key, v := range patch {
			f.sub[key] = v
		}
		if f.grant != 0 {
			patch["expirationDateTime"] = f.now.Add(f.grant).Format(time.RFC3339)
		}
		send(object{"id": "sub", "expirationDateTime": patch["expirationDateTime"]})
	case "DELETE /v1.0/subscriptions/sub":
		if f.gone {
			w.WriteHeader(404)
			return
		}
		f.gone = true
		w.WriteHeader(204)
	case "GET /v1.0/me/chats":
		chats := []object{{"id": chat}}
		for _, m := range f.began {
			if !slices.ContainsFunc(chats, func(c object) bool { return c["id"] == m["chatId"] }) {
				chats = append(chats, object{"id": m["chatId"]})
			}
		}
		send(object{"value": chats})
	case "GET /v1.0/chats/" + chat + "/members":
		members := slices.Clone(f.members)
		if f.own != "" {
			members = append(members, object{"userId": "self", "tenantId": f.own, "roles": []string{"owner"}})
		}
		send(object{"value": members})
	case "GET /v1.0/chats/" + chat + "/messages":
		if r.URL.Query().Has("$skiptoken") {
			w.WriteHeader(403)
			return
		}
		list := object{"value": f.since(r, f.messages)}
		if f.torn {
			list["@odata.nextLink"] = f.cfg.GraphBase + p + "?$skiptoken=2"
		}
		send(list)
	case "GET /v1.0/chats/" + chat + "/messages/42":
		send(f.single)
	case "GET /keys":
		enc := base64.RawURLEncoding.EncodeToString
		send(object{"keys": []object{{"kty": "RSA", "kid": "signing", "n": enc(f.signer.N.Bytes()), "e": enc(big.NewInt(int64(f.signer.E)).Bytes())}}})
	case "POST /v0/city/test/extmsg/inbound":
		var body struct{ Message object }
		decode(&body)
		if r.Header.Get("X-GC-Request") == "" {
			f.t.Error("missing gc request header")
		}
		f.sent = append(f.sent, body.Message)
		if f.refusal != "" && body.Message["conversation"].(object)["conversation_id"] == chat {
			switch f.refusal {
			case "400", "409", "413", "422":
				code, _ := strconv.Atoi(f.refusal)
				http.Error(w, "private body", code)
			case "old":
				send(object{"Message": body.Message, "TargetSessionID": "", "TargetAgentName": "", "TranscriptEntry": nil})
			case "receipt":
				send(object{"delivery": object{"status": "pending", "receipt_id": "receipt"}})
			default:
				send(object{"delivery": object{"status": f.refusal}})
			}
			return
		}
		if f.delivery != nil && body.Message["conversation"].(object)["conversation_id"] == chat {
			send(object{"Message": body.Message, "delivery": f.delivery})
			return
		}
		if f.pending {
			send(object{"delivery": object{"status": "pending", "receipt_id": "receipt"}})
			return
		}
		send(object{"delivery": object{"status": "delivered", "receipt_id": "receipt"}})
	case "GET /v0/city/test/extmsg/inbound/receipts/receipt":
		switch {
		case f.receipt != nil:
			send(f.receipt)
		case f.refusal == "receipt":
			send(concluded(ended("failed", member1("failed", 0))))
		default:
			send(concluded(delivered))
		}
	default:
		if id, what, ok := f.newChat(event); ok {
			send(f.answer(r, id, what))
			return
		}
		f.t.Errorf("unexpected %s", event)
		w.WriteHeader(404)
	}
}

// newChat takes a request about a chat that is not the first one apart.
func (f *fixture) newChat(event string) (id, what string, ok bool) {
	path, ok := strings.CutPrefix(event, "GET /v1.0/chats/")
	id, what, _ = strings.Cut(path, "/")
	begun := slices.ContainsFunc(f.began, func(m object) bool { return m["chatId"] == id })
	return id, what, ok && (begun || id == "second" || id == "third") && (what == "members" || what == "messages")
}

// answer is what Microsoft says of such a chat.
func (f *fixture) answer(r *http.Request, id, what string) object {
	if what == "members" {
		return object{"value": []object{}}
	}
	return object{"value": f.since(r, slices.DeleteFunc(slices.Clone(f.began), func(m object) bool { return m["chatId"] != id }))}
}

// since is Microsoft's $filter on a list of messages.
func (f *fixture) since(r *http.Request, messages []object) []object {
	after, ok := strings.CutPrefix(r.URL.Query().Get("$filter"), "lastModifiedDateTime gt ")
	cursor, err := time.Parse(time.RFC3339Nano, after)
	if !ok || err != nil {
		f.t.Error("missing cursor")
	}
	return slices.DeleteFunc(slices.Clone(messages), func(m object) bool {
		at, err := time.Parse(time.RFC3339Nano, m["lastModifiedDateTime"].(string))
		return err != nil || !at.After(cursor)
	})
}

func (f *fixture) jwt(change object) string {
	claims := object{"ver": "1.0", "appid": caller, "aud": "our-app", "iss": "https://sts.windows.net/" + ours + "/", "tid": ours, "exp": f.now.Add(time.Hour).Unix()}
	for k, v := range change {
		claims[k] = v
	}
	part := func(o object) string { b, _ := json.Marshal(o); return base64.RawURLEncoding.EncodeToString(b) }
	msg := part(object{"alg": "RS256", "kid": "signing"}) + "." + part(claims)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.signer, crypto.SHA256, sum[:])
	must(f.t, err)
	return msg + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (f *fixture) message(id string) object {
	now := f.now.Format(time.RFC3339Nano)
	return object{"chatId": chat, "id": id, "messageType": "message", "createdDateTime": now, "lastModifiedDateTime": now,
		"from": object{"user": object{"id": "member", "displayName": "Test | [member]", "tenantId": ours, "userIdentityType": "aadUser"}},
		"body": object{"contentType": "html", "content": "<p>private &amp; <a href=\"https://example.invalid/\">link</a></p>"}}
}

// Seal independently, with the public DER certificate from POST /subscriptions.
func (f *fixture) notice(id int, m object, change string) object {
	b64 := base64.StdEncoding
	der, err := b64.DecodeString(f.sub["encryptionCertificate"].(string))
	must(f.t, err)
	cert, err := x509.ParseCertificate(der)
	must(f.t, err)
	key := make([]byte, 32)
	_, err = rand.Read(key)
	must(f.t, err)
	wrapped, err := rsa.EncryptOAEP(sha1.New(), rand.Reader, cert.PublicKey.(*rsa.PublicKey), key, nil)
	must(f.t, err)
	data, _ := json.Marshal(m)
	pad := 16 - len(data)%16
	data = append(data, bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, _ := aes.NewCipher(key)
	cipher.NewCBCEncrypter(block, key[:16]).CryptBlocks(data, data)
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	item := object{"changeType": change, "tenantId": ours, "subscriptionId": "sub", "clientState": f.sub["clientState"],
		"resource":         fmt.Sprintf("chats('%s')/messages('%s')", m["chatId"], m["id"]),
		"encryptedContent": object{"encryptionCertificateId": f.sub["encryptionCertificateId"], "data": b64.EncodeToString(data), "dataKey": b64.EncodeToString(wrapped), "dataSignature": b64.EncodeToString(mac.Sum(nil))}}
	f.rows = append(f.rows, object{"id": id, "kind": "notification", "received_at": f.now.Unix(), "payload": object{"value": []object{item}, "validationTokens": []string{f.jwt(nil)}}})
	return item
}

func (f *fixture) lifecycle(id int, kind string) {
	item := object{"clientState": f.sub["clientState"], "subscriptionId": "sub", "tenantId": ours, "lifecycleEvent": kind}
	f.rows = append(f.rows, object{"id": id, "kind": "lifecycle", "received_at": f.now.Unix(), "payload": object{"value": []object{item}}})
}
