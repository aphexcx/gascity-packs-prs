package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/token"
	"golang.org/x/oauth2"
	api "google.golang.org/api/chat/v1"
)

var joinSpaceName = regexp.MustCompile(`^spaces/[A-Za-z0-9_-]+$`)
var joinMessageName = regexp.MustCompile(`^spaces/[A-Za-z0-9_-]+/messages/[A-Za-z0-9_.-]+$`)

type joinInput struct {
	Space   string `json:"space"`
	Request bool   `json:"request"`
	Yes     string `json:"yes"`
	Check   bool   `json:"check"`
	// yesGiven is whether the request named a yes at all, even an empty one:
	// on a teammate's direct chat any yes answers no_code_needed.
	yesGiven bool
}

type joinResult struct {
	Result           string `json:"result"`
	Message          string `json:"message"`
	Code             string `json:"code,omitempty"`
	ExpiresAt        string `json:"expires_at,omitempty"`
	Recorded         bool   `json:"recorded"`
	RecordError      string `json:"record_error,omitempty"`
	PermissionError  string `json:"permission_error,omitempty"`
	FailureKind      string `json:"failure_kind,omitempty"`
	GoogleHTTPStatus int    `json:"google_http_status,omitempty"`
	GoogleStatus     string `json:"google_status,omitempty"`
	GoogleReason     string `json:"google_reason,omitempty"`
	// basis is the road the attempt took to the one write, for the record
	// and the log line only; unexported, the answer never carries it.
	basis string
}

// The roads to the join's one write (C7, F5), as the record names them.
const (
	basisOwnerYes = "owner_yes"
	basisTeammate = "teammate_direct"
)

// onRoad marks an answer given after the attempt reached a road.
func onRoad(basis string, r joinResult) joinResult { r.basis = basis; return r }

// decodeJoin rejects duplicate fields as well as unknown fields: a second room
// cannot silently overwrite the first even if a caller bypasses the shell.
func decodeJoin(w http.ResponseWriter, r *http.Request) (joinInput, error) {
	var input joinInput
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return input, errors.New("Supply one join request object.")
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return input, errors.New("Supply one join request object.")
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return input, errors.New("Supply each join field once; only one room is allowed.")
		}
		seen[name] = true
		var target any
		switch name {
		case "space":
			target = &input.Space
		case "request":
			target = &input.Request
		case "yes":
			target = &input.Yes
		case "check":
			target = &input.Check
		default:
			return input, errors.New("Unknown join field; only space, request, yes and check are allowed.")
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil || string(raw) == "null" || json.Unmarshal(raw, target) != nil {
			return input, errors.New("Supply one room id and one join action with the expected value types.")
		}
	}
	if _, err = d.Token(); err != nil {
		return input, errors.New("Supply one join request object.")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return input, errors.New("Supply one join request object.")
	}
	if input.Check {
		if len(seen) != 1 {
			return input, errors.New("--check takes no room and no approval action.")
		}
		return input, nil
	}
	if !validSpace(input.Space) || !joinSpaceName.MatchString(input.Space) {
		return input, errors.New("Supply one exact room id as --space spaces/ID; lists and wildcards are not allowed.")
	}
	if input.Request && seen["yes"] {
		return input, errors.New("Choose one action: --request or --yes MESSAGE.")
	}
	input.yesGiven = seen["yes"]
	return input, nil
}

func (s *Server) joinHTTP(w http.ResponseWriter, r *http.Request) {
	ready := s.Health().State != "initializing" && s.Health().State != "recovery-required"
	if s.opts.LedgerReady != nil {
		ready = s.opts.LedgerReady()
	}
	if !ready {
		// The HTTP listener precedes ledger load. Neither a check nor an invalid
		// command may replace the existing file with the initial empty ledger.
		s.opts.Logger.Info("gchat join", "operation", "join", "at", time.Now().UTC(), "space", "", "owner_message", "", "result", "state_unavailable")
		respond(w, http.StatusServiceUnavailable, joinResult{Result: "state_unavailable", Message: "The adapter is loading its state. Nothing changed; run it again.", RecordError: "The local attempt record could not be saved before state was loaded."})
		return
	}
	input, err := decodeJoin(w, r)
	status := http.StatusOK
	var result joinResult
	if err != nil {
		status = http.StatusBadRequest
		result = joinResult{Result: "invalid_request", Message: err.Error()}
	} else {
		result = s.runJoin(r.Context(), input)
		result.Message = s.hint(result.Message)
	}
	// Even a refused attempt gets a minimal audit. Malformed values never enter
	// it: neither arbitrary request text nor a code passed as a bad argument.
	space, owner := input.Space, input.Yes
	if !joinSpaceName.MatchString(space) {
		space = ""
	}
	if !joinMessageName.MatchString(owner) {
		owner = ""
	}
	at := time.Now().UTC()
	audit := ledger.JoinAttempt{At: at, Space: space, OwnerMessage: owner, Result: result.Result, Basis: result.basis}
	err = s.settle(r.Context(), func(l *ledger.Ledger) error { l.JoinAttempts = append(l.JoinAttempts, audit); return nil })
	result.Recorded = err == nil
	if err != nil {
		result.RecordError = "The local attempt record could not be saved."
	}
	line := []any{"operation", "join", "at", at, "space", space, "owner_message", owner, "result", result.Result}
	if result.basis != "" {
		line = append(line, "basis", result.basis)
	}
	if result.FailureKind != "" {
		line = append(line, "cause_kind", result.FailureKind, "failure_kind", result.FailureKind)
	}
	if result.GoogleHTTPStatus > 0 {
		line = append(line, "http_status", result.GoogleHTTPStatus, "google_http_status", result.GoogleHTTPStatus)
	}
	if result.GoogleStatus != "" {
		line = append(line, "google_status", result.GoogleStatus)
	}
	if result.GoogleReason != "" {
		line = append(line, "google_reason", result.GoogleReason)
	}
	s.opts.Logger.Info("gchat join", line...)
	respond(w, status, result)
}

func noJoinYes(reason string) joinResult { return joinResult{Result: "no_owner_yes", Message: reason} }

func joinPermission(ctx context.Context, cfg config.Config) (*oauth2.Token, joinResult) {
	tok, err := token.MintJoin(ctx, cfg.Secrets.KeyholderSocket)
	if err == nil {
		return tok, joinResult{}
	}
	if code := token.JoinRefusal(err); code != "" {
		message := "The permission could not be given for another reason. The admin's permission step will not fix it; nothing changed."
		switch code {
		case "delegation_not_authorized":
			message = joinAdminStep
		case "scope_not_allowed":
			message = joinSoftwareStep
		}
		return nil, joinResult{Result: "permission_missing", Message: message, PermissionError: code}
	}
	return nil, joinResult{Result: "google_no_answer", Message: "The key holder did not answer with a usable permission. Nothing changed; run it again."}
}

// errJoinIdentityChanged leaves the owner's yes unspent: the consumption update
// saves nothing when the identity no longer matches the one the join read.
var errJoinIdentityChanged = errors.New("join identity changed")

const joinUnknownIdentity = "The identity is not known safely yet. Nothing changed; try again after the adapter learns its identity."

func (s *Server) runJoin(ctx context.Context, input joinInput) joinResult {
	cfg := s.configuration()
	if cfg.Secrets.TokenSource != config.TokenSourceKeyholder {
		answer := joinReply("not_available")
		if s.waitsForAccept(ctx, input.Space) {
			answer.Message = acceptText
		}
		return answer
	}
	if input.Check {
		_, failure := joinPermission(ctx, cfg) // Deliberately discard this token.
		if failure.Result != "" {
			return failure
		}
		return joinReply("permission_present")
	}
	unlock, err := s.lock(ctx, "join:"+input.Space)
	if err != nil {
		return joinReply("google_no_answer")
	}
	defer unlock()
	if s.available() != nil {
		return joinResult{Result: "google_no_answer", Message: "The adapter is not ready to check this invitation. Nothing changed; run it again."}
	}
	c, _ := s.clients()
	identity, err := c.JoinIdentity()
	if err != nil {
		return noJoinYes(joinUnknownIdentity)
	}
	// The join waits on Google and the key holder after this read. Recheck the
	// identity before the yes is spent and again before the one write.
	stillMine := func() bool { id, err := c.JoinIdentity(); return err == nil && id == identity }
	membership, err := c.ReadOwnMembership(ctx, input.Space, identity)
	state := ""
	if membership != nil {
		state = membership.State
	}
	answer := joinAnswer("read", state, err)
	if s.refusedForAccept(ctx, input.Space, err) {
		answer.Message = acceptText
	}
	if answer.Result != "" {
		return answer
	}
	// Only an INVITED read reaches here. Already-member never consults an
	// owner's message or requests a write token. A teammate's direct chat
	// (C7) is decided first: its rule works by itself, whatever owners the
	// box has.
	if s.teammateDirect(ctx, c, input.Space, identity) {
		return s.joinTeammate(ctx, cfg, c, input, identity, stillMine)
	}
	book := s.ownerBook(cfg)
	if !book.Any() {
		return noJoinYes("No owner is configured for this box.")
	}
	if input.Request {
		return s.requestJoin(ctx, cfg, input.Space, identity)
	}
	if input.Yes == "" {
		return noJoinYes("Supply the owner's direct message with --yes MESSAGE.")
	}
	snapshot, err := s.snapshot(ctx)
	if err != nil {
		return noJoinYes("The approval record could not be read. Nothing changed.")
	}
	pending := snapshot.JoinRequests[input.Space]
	if pending == nil {
		return noJoinYes("Request approval for this room first with --request.")
	}
	if pending.Used {
		return noJoinYes("This request was already used.")
	}
	if !time.Now().Before(pending.ExpiresAt) {
		return noJoinYes("This request has expired.")
	}
	if pending.Identity != identity {
		return noJoinYes("This request belongs to a different identity. Request approval again.")
	}
	if !joinMessageName.MatchString(input.Yes) {
		return noJoinYes("Supply the owner's message name as spaces/ID/messages/ID.")
	}
	reason, approverStill := checkOwnerYes(ctx, c, book, input.Yes, identity, pending.CreatedAt, pending.ExpiresAt, pending.CodeHash, "join", "room's")
	if reason != "" {
		return noJoinYes(reason)
	}
	tok, failure := joinPermission(ctx, cfg)
	if failure.Result != "" {
		return failure
	}
	create, err := c.PrepareJoinSelf(ctx, input.Space, identity, tok)
	if err != nil {
		return joinResult{Result: "google_no_answer", Message: "The permission could not be used to join. Nothing changed; run it again with the same owner's yes."}
	}
	// Commit consumption before the only write. A crash or an ambiguous response
	// can never revive this approval; a retry first reads the actual membership.
	if err = s.update(ctx, func(l *ledger.Ledger) error {
		p := l.JoinRequests[input.Space]
		if p == nil || p.Used || p.CodeHash != pending.CodeHash || !time.Now().Before(p.ExpiresAt) {
			return errors.New("approval changed or expired")
		}
		if !stillMine() {
			return errJoinIdentityChanged
		}
		p.Used = true
		return nil
	}); errors.Is(err, errJoinIdentityChanged) {
		return noJoinYes(joinUnknownIdentity)
	} else if err != nil {
		return noJoinYes("The approval could not be saved as used, or it expired. Nothing changed; request approval again.")
	}
	if !stillMine() {
		return onRoad(basisOwnerYes, noJoinYes("The identity is not known safely yet. Nothing was sent to Google, but this owner's yes is now used; request approval again after the adapter learns its identity."))
	}
	if !approverStill() {
		return onRoad(basisOwnerYes, noJoinYes("The owner who said yes is no longer an owner of this box. Nothing was sent to Google, but this yes is now used."))
	}
	return onRoad(basisOwnerYes, joinWrite(ctx, c, input.Space, create))
}

// joinWrite sends the join's one write and says what Google answered.
func joinWrite(ctx context.Context, c *chat.Client, space string, create func() (*api.Membership, error)) joinResult {
	membership, err := create()
	state := ""
	if membership != nil {
		state = membership.State
	}
	answer := joinAnswer("create", state, err)
	if answer.Result == "joined" {
		name := space
		if room, e := c.GetSpace(ctx, space); e == nil && room != nil && room.DisplayName != "" {
			name = room.DisplayName
		}
		answer.Message = fmt.Sprintf("Joined %s. People in this room can now write to this identity.", name)
	}
	return answer
}

// teammateDirect is C7's test of a teammate's direct chat, asked only after
// Google showed the identity INVITED. It holds when ALL five hold: Google
// types the space DIRECT_MESSAGE; one read of its members gives exactly one
// member who is not the identity, and that member is a human; that member's
// domain id, as Google gives it, is not empty; the identity's own domain id,
// as the adapter learned it from Google, is not empty; the two are equal. It
// reads Google's answers and the adapter's learned value and nothing else:
// no setting, no mail domain and no address decides it.
func (s *Server) teammateDirect(ctx context.Context, c *chat.Client, space, identity string) bool {
	learned, err := s.snapshot(ctx)
	// The learned domain id is the identity's own only while the state names
	// the identity the join read.
	if err != nil || learned.IdentityUserID != identity || learned.IdentityDomainID == "" {
		return false
	}
	own := learned.IdentityDomainID
	room, err := c.GetSpace(ctx, space)
	if err != nil || room == nil || room.SpaceType != "DIRECT_MESSAGE" {
		return false
	}
	members, err := c.ReadMembers(ctx, space)
	if err != nil {
		s.logMembershipReadFailure(space, err)
		return false
	}
	var other *api.User
	for _, m := range members {
		if m != nil && m.Member != nil && m.Member.Name == identity {
			continue
		}
		// A second member, or one that is not a person's account (a Google
		// Group), means this is not one teammate's direct chat.
		if other != nil || m == nil || m.Member == nil {
			return false
		}
		other = m.Member
	}
	return other != nil && other.Type == "HUMAN" && other.DomainId != "" && other.DomainId == own
}

func (s *Server) logMembershipReadFailure(space string, err error) {
	ge, ok := chat.ExtractGoogleError(err)
	if !ok {
		return
	}
	kind, _ := chat.Classify(err)
	attrs := []any{"operation", "membership_read", "space", space, "cause_kind", kind, "failure_kind", kind, "http_status", ge.HTTPStatus}
	attrs = appendGoogleLogAttrs(attrs, ge)
	s.opts.Logger.Warn("membership read failed", attrs...)
}

// joinTeammate is the teammate's road (C7, F5). The bare form asks for the
// permission and makes the one write with no request and no owner's message,
// and reads the identity again immediately before the write. With --request
// or --yes nothing is minted, used or written.
func (s *Server) joinTeammate(ctx context.Context, cfg config.Config, c *chat.Client, input joinInput, identity string, stillMine func() bool) joinResult {
	if input.Request || input.yesGiven {
		return joinResult{Result: "no_code_needed", Message: fmt.Sprintf(joinNoCodeNeeded, input.Space)}
	}
	tok, failure := joinPermission(ctx, cfg)
	if failure.Result != "" {
		return onRoad(basisTeammate, failure)
	}
	create, err := c.PrepareJoinSelf(ctx, input.Space, identity, tok)
	if err != nil {
		return onRoad(basisTeammate, joinResult{Result: "google_no_answer", Message: "The permission could not be used to join. Nothing changed; run it again."})
	}
	if !stillMine() {
		return onRoad(basisTeammate, noJoinYes(joinUnknownIdentity))
	}
	return onRoad(basisTeammate, joinWrite(ctx, c, input.Space, create))
}

func (s *Server) requestJoin(ctx context.Context, cfg config.Config, space, identity string) joinResult {
	_, failure := joinPermission(ctx, cfg) // Check only; the write mints a new token.
	if failure.Result != "" {
		return failure
	}
	code, err := approvalCode()
	if err != nil {
		return noJoinYes("An approval code could not be made. Nothing changed.")
	}
	now := time.Now().UTC()
	pending := &ledger.JoinRequest{CodeHash: joinCodeHash(code), Identity: identity, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
	if err := s.update(ctx, func(l *ledger.Ledger) error {
		if l.JoinRequests == nil {
			l.JoinRequests = map[string]*ledger.JoinRequest{}
		}
		l.JoinRequests[space] = pending
		return nil
	}); err != nil {
		return noJoinYes("The approval request could not be saved. Nothing changed.")
	}
	result := joinReply("requested")
	name := space
	c, _ := s.clients()
	if room, err := c.GetSpace(ctx, space); err == nil && room != nil && room.DisplayName != "" {
		name = room.DisplayName
	}
	result.Message = fmt.Sprintf("Ask the owner in a direct message about room %q (%s). To say yes, reply with this room's code alone, nothing else, before it expires in 24 hours.", name, space)
	result.Code = code
	result.ExpiresAt = pending.ExpiresAt.Format(time.RFC3339Nano)
	return result
}

// approvalCode is a one-time code of the join's shape: 10 characters.
func approvalCode() (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	raw := make([]byte, 10)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	for i := range raw {
		raw[i] = alphabet[int(raw[i])%len(alphabet)]
	}
	return string(raw), nil
}

func joinCodeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// checkOwnerYes is the one check of an owner's yes, for a room's join and for
// an owner's removal: the message, its sender, its space, its time and its
// code. act and whose name the change and its request in the refusals
// ("join" and "room's"; "removal" and "request's"). A good yes also answers
// a check of the same owner rule to ask again right before the one write.
func checkOwnerYes(ctx context.Context, c *chat.Client, book *owners.Book, name, identity string, created, expires time.Time, codeHash, act, whose string) (string, func() bool) {
	m, err := c.GetMessage(ctx, name)
	if err != nil || m == nil || m.Name != name {
		return "The owner's message could not be read. Nothing changed.", nil
	}
	if m.Sender != nil && m.Sender.Name == identity {
		return "The identity cannot approve its own " + act + ".", nil
	}
	owner, address := c.JoinOwner(ctx, book, m.Sender)
	if !owner {
		return "The message sender is not an owner of this box.", nil
	}
	parts := strings.Split(name, "/")
	space, err := c.GetSpace(ctx, strings.Join(parts[:2], "/"))
	if err != nil || space == nil || space.SpaceType != "DIRECT_MESSAGE" {
		return "The owner's yes must be in a direct message.", nil
	}
	posted, err := time.Parse(time.RFC3339Nano, m.CreateTime)
	if err != nil {
		return "The owner's message has no valid creation time.", nil
	}
	if !posted.After(created) {
		return "The message was written before this request.", nil
	}
	if !posted.Before(expires) {
		return "The message was written after this request expired.", nil
	}
	code := strings.ToUpper(strings.TrimSpace(m.Text))
	if subtle.ConstantTimeCompare([]byte(joinCodeHash(code)), []byte(codeHash)) == 1 {
		sender := m.Sender.Name
		return "", func() bool { return book.Owner(sender, address) }
	}
	return "The owner must reply with this " + whose + " code alone, nothing else.", nil
}
