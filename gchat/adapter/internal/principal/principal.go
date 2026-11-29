// Package principal decides which class a Chat sender belongs to. Who is an
// owner is the owners package's one answer: root's copy on a box, otherwise
// the settings' addresses and Chat ids (GCHAT_OWNERS). The organization is a mail domain
// (GCHAT_ORGANIZATION_DOMAIN) or, failing that, the Workspace domain id the
// identity itself belongs to, learned from its own messages. Addresses come
// from the Workspace directory (People API, directory.readonly); without
// that scope the frame shows Chat's users/<id> instead.
package principal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/provenance"
	"gchat-adapter/internal/token"
	"golang.org/x/oauth2"
	api "google.golang.org/api/chat/v1"
	"google.golang.org/api/googleapi"
)

// Lookup answers a Chat user's address from the directory, or "" with an error.
type Lookup func(ctx context.Context, userID string) (string, error)

// Options configures a Resolver.
type Options struct {
	// Logger receives one warning per directory failure cause, when supplied.
	Logger *WarningLog
	// Owners are addresses (user@example.com) or Chat ids (users/123), the
	// settings' owners. They count only where root's directory is absent.
	Owners []string
	// Book answers who is an owner. Nil means owners.New(Owners) on the
	// fixed directory; a Book given here carries its own settings.
	Book *owners.Book
	// OrganizationDomain is the organization's mail domain; empty means unknown.
	OrganizationDomain string
	// Lookup resolves users/<id> to an address; nil means no directory.
	Lookup Lookup
	// Now and FailureTTL bound how often a failed lookup is retried (default 10 minutes).
	Now        func() time.Time
	FailureTTL time.Duration
}

// Resolver classifies senders, caching directory answers for the process.
type Resolver struct {
	book    *owners.Book
	domain  string
	lookup  Lookup
	logger  *WarningLog
	warned  map[string]bool
	now     func() time.Time
	ttl     time.Duration
	mu      sync.Mutex
	address map[string]string    // users/<id> -> address, "" when the directory has none
	failed  map[string]time.Time // users/<id> -> when a lookup last failed
}

func New(o Options) *Resolver {
	r := &Resolver{book: o.Book, domain: strings.ToLower(strings.TrimSpace(o.OrganizationDomain)), lookup: o.Lookup,
		now: o.Now, ttl: o.FailureTTL, address: map[string]string{}, failed: map[string]time.Time{},
		logger: o.Logger, warned: map[string]bool{}}
	if r.book == nil {
		r.book = owners.New(o.Owners, nil)
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.ttl == 0 {
		r.ttl = 10 * time.Minute
	}
	return r
}

// Book is the one answer to who is an owner that this resolver frames with.
func (r *Resolver) Book() *owners.Book { return r.book }

// Speaker is the frame's view of a sender. identityDomain is the Workspace
// domain id of the identity itself ("" when not yet known).
func (r *Resolver) Speaker(ctx context.Context, u *api.User, identityDomain string) provenance.Speaker {
	if u == nil {
		return provenance.Speaker{Class: provenance.External}
	}
	s := provenance.Speaker{Name: u.DisplayName, Address: u.Name, Class: provenance.External, Bot: u.Type == "BOT"}
	if u.IsAnonymous {
		if s.Name == "" {
			s.Name = "deleted user"
		}
		return s
	}
	if s.Bot {
		return s
	}
	address := r.resolve(ctx, u.Name)
	if address != "" {
		s.Address = address
	}
	switch {
	case r.book.Owner(u.Name, address):
		s.Class = provenance.Owner
	case address != "" && r.domain != "" && strings.HasSuffix(strings.ToLower(address), "@"+r.domain):
		s.Class = provenance.Organization
	case identityDomain != "" && u.DomainId == identityDomain:
		s.Class = provenance.Organization
	}
	return s
}

// Reclass is a frame's class asked again when the frame is delivered: an
// owner label stands only while the one owner function still gives it for
// the sender's Chat id and the sender's address now (the directory's, as
// Speaker reads it; never the address the frame shows, which may since
// belong to someone else). A label it no longer gives falls to organization
// when that address shows the organization's mail domain, and to external
// otherwise: what the frame said of the Workspace domain id is not kept, so
// the fall is to the safe side. Reclass never raises a frame to owner:
// Speaker decided the other classes with what the frame does not keep (a
// deleted user, a bot), so they stand as decided.
func (r *Resolver) Reclass(ctx context.Context, id string, class provenance.Class, bot bool) provenance.Class {
	if class != provenance.Owner || bot {
		return class
	}
	address := ""
	if id != "" {
		address = r.resolve(ctx, id)
	}
	switch {
	case id != "" && r.book.Owner(id, address):
		return provenance.Owner
	case address != "" && r.domain != "" && strings.HasSuffix(strings.ToLower(address), "@"+r.domain):
		return provenance.Organization
	}
	return provenance.External
}

type cacheTimeKey struct{}

// BeforeFill captures the directory-cache decision time for this speaker.
// A slow optional GET must not expire a cached failure within the same turn.
func (r *Resolver) BeforeFill(ctx context.Context) context.Context {
	if r.lookup == nil {
		return ctx
	}
	return context.WithValue(ctx, cacheTimeKey{}, r.now())
}

func (r *Resolver) resolve(ctx context.Context, id string) string {
	if r.lookup == nil || id == "" {
		return ""
	}
	r.mu.Lock()
	address, known := r.address[id]
	failedAt, failed := r.failed[id]
	r.mu.Unlock()
	if known {
		return address
	}
	if failed {
		at, ok := ctx.Value(cacheTimeKey{}).(time.Time)
		if !ok {
			at = r.now()
		}
		if at.Sub(failedAt) < r.ttl {
			return ""
		}
	}
	// Inbound holds its delivery gate while classifying a speaker. A stalled
	// directory must not hold that gate indefinitely.
	lookupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	address, err := r.lookup(lookupCtx, id)
	var cause string
	if r.logger != nil && (err != nil || address == "") {
		cause = directoryCause(err)
	}
	r.mu.Lock()
	warn := cause != "" && !r.warned[cause]
	if warn {
		r.warned[cause] = true
	}
	if err != nil {
		r.failed[id] = r.now()
		address = ""
	} else {
		delete(r.failed, id)
		r.address[id] = address
	}
	r.mu.Unlock()
	if warn {
		r.logger.Report("", cause)
	}
	return address
}

var userID = regexp.MustCompile(`^users/(\d+)$`)

var (
	errBadID     = errors.New("not a Chat user id")
	errNoAddress = errors.New("people.get: no address")
)

type directoryHTTPStatus int

func (status directoryHTTPStatus) Error() string {
	return fmt.Sprintf("people.get: HTTP %d", status)
}

// LookupHTTPStatus returns the status carried by a lookup or by its token
// exchange. An ordinary transport error and its possibly private text are opaque.
func LookupHTTPStatus(err error) int {
	switch e := err.(type) {
	case nil:
		return 0
	case directoryHTTPStatus:
		return int(e)
	case *googleapi.Error:
		return e.Code
	case *oauth2.RetrieveError:
		if e.Response != nil {
			return e.Response.StatusCode
		}
	case interface{ Unwrap() []error }:
		for _, child := range e.Unwrap() {
			if status := LookupHTTPStatus(child); status != 0 {
				return status
			}
		}
	case interface{ Unwrap() error }:
		return LookupHTTPStatus(e.Unwrap())
	default:
		return token.KeyholderHTTPStatus(err)
	}
	return 0
}

func directoryCause(err error) string {
	if status := LookupHTTPStatus(err); status != 0 {
		return "http_" + strconv.Itoa(status)
	}
	var netErr net.Error
	switch {
	case err == nil:
		return "not_found"
	case errors.Is(err, errBadID):
		return "bad_id"
	case errors.Is(err, errNoAddress):
		return "no_address"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return "timeout"
	default:
		return "error"
	}
}

// DirectoryLookup reads a person's primary address from the People API with
// the authenticated client; peopleBase is the API root. A user outside the
// directory answers "" without error, so it is not asked again.
func DirectoryLookup(client *http.Client, peopleBase string) Lookup {
	base := strings.TrimRight(peopleBase, "/")
	return func(ctx context.Context, id string) (string, error) {
		m := userID.FindStringSubmatch(id)
		if m == nil {
			return "", fmt.Errorf("%w: %q", errBadID, id)
		}
		// people.get takes ReadSourceType values only: PROFILE answers for a
		// Workspace user with directory.readonly. The DIRECTORY_* names belong to
		// searchDirectoryPeople; a wrong one here is HTTP 400 (seen live).
		q := url.Values{"personFields": {"emailAddresses"}, "sources": {"READ_SOURCE_TYPE_PROFILE"}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/people/"+m[1]+"?"+q.Encode(), nil)
		if err != nil {
			return "", err
		}
		res, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		switch res.StatusCode {
		case http.StatusOK:
		case http.StatusNotFound:
			return "", nil
		default:
			return "", directoryHTTPStatus(res.StatusCode)
		}
		var person struct {
			EmailAddresses []struct {
				Value    string `json:"value"`
				Metadata struct {
					Primary bool `json:"primary"`
				} `json:"metadata"`
			} `json:"emailAddresses"`
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&person); err != nil {
			return "", err
		}
		for _, e := range person.EmailAddresses {
			if e.Metadata.Primary && e.Value != "" {
				return e.Value, nil
			}
		}
		for _, e := range person.EmailAddresses {
			if e.Value != "" {
				return e.Value, nil
			}
		}
		return "", errNoAddress
	}
}
