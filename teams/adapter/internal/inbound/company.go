package inbound

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"teams-adapter/internal/graph"
)

// signInService is Microsoft's public sign-in service. It says without a
// sign-in which company a domain belongs to: the issuer in the domain's OpenID
// configuration carries the company's id
// (learn.microsoft.com/entra/identity-platform/v2-protocols-oidc).
const signInService = "https://login.microsoftonline.com/"

var (
	companyID     = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	companyDomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	companyIssuer = regexp.MustCompile(`^https://login\.microsoftonline\.com/([^/]+)/v2\.0$`)
)

// lack is why no message is read, in words for a person. The log has the
// cause alone.
type lack struct{ cause, sentence string }

func (l *lack) Error() string { return l.cause }

// unsettled stands from the start until the reader knows its company and that
// the state file is its own.
const unsettled = "The adapter does not know yet whose messages this box takes, so no message from Teams is read yet; " +
	"it asks again by itself, and nobody has to act unless this lasts"

// tell keeps the words of a lack for the status, until the reader goes on. The
// status has them at once: the rest of a cycle can take a minute.
func (r *Reader) tell(err error) error {
	var l *lack
	switch {
	case err == nil:
		r.lost = ""
	case errors.As(err, &l):
		if r.lost != l.sentence {
			r.log.Warn("Teams messages not read", "reason", l.cause)
		}
		r.lost = l.sentence
	}
	r.mu.Lock()
	r.status.lost = r.lost
	r.mu.Unlock()
	return err
}

// unanswered is a question about a domain that brought no id. Nobody asks
// again before until, whatever wakes the reader.
type unanswered struct {
	name  string
	why   *lack
	until time.Duration
}

// findCompany settles which company this box takes notices of. Microsoft names
// a company by its id alone, and the key holder can be set to the id or to one
// of the company's domains. An id that was found once stays in the state file,
// so no later question can make the box deaf.
func (r *Reader) findCompany(ctx context.Context, setting string) error {
	const cure = "so no message from Teams is read; set the key holder to the company's id or to one of its domains, and restart the service"
	// Before all that is known already: that belongs to a company with a name.
	if setting == "" {
		return &lack{"the key holder names no company", "The key holder does not say which company the box is set to, " + cure}
	}
	name := strings.ToLower(setting)
	switch {
	case companyID.MatchString(name):
		r.domain, r.company = "", name
		return nil
	case r.company != "" && r.domain == name:
		return nil
	case r.s.Domain == name && companyID.MatchString(r.s.Company):
		r.domain, r.company = name, r.s.Company
		return nil
	}
	if q := r.unanswered; q.why != nil && q.name == name && r.up() < q.until {
		return q.why
	}
	if len(name) > 253 || !companyDomain.MatchString(name) {
		return &lack{"the company is neither an id nor a domain", fmt.Sprintf("The key holder is set to %q, which is neither a company's id nor a domain, %s", setting, cure)}
	}
	ask, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var about struct{ Issuer string }
	header, err := exchange(ask, "GET", r.signIn+name+"/v2.0/.well-known/openid-configuration", "", nil, &about)
	if ctx.Err() != nil {
		return errRemote // the reader stopped asking, and Microsoft said nothing
	}
	found := companyIssuer.FindStringSubmatch(strings.ToLower(about.Issuer))
	var why *lack
	switch {
	case err == responseCode(400) || err == responseCode(404):
		why = &lack{"the company's domain is unknown to Microsoft", fmt.Sprintf("Microsoft knows no company by the domain %q that the key holder is set to, %s", setting, cure)}
	case err != nil || found == nil || !companyID.MatchString(found[1]):
		why = &lack{"Microsoft did not name the company", fmt.Sprintf("Microsoft did not say which company the domain %q belongs to, so no message from Teams is read yet; "+
			"the adapter asks again by itself, and nobody has to act unless this lasts", setting)}
	}
	if why != nil {
		wait := min(max(graph.RetryAfter(header.Get("Retry-After")), retryAfter), longestRetry)
		r.unanswered = unanswered{name, why, r.up() + wait}
		return why
	}
	r.domain, r.company = name, found[1]
	r.log.Info("Teams company found by its domain")
	return nil
}

// otherAccount is for a state file that cannot be shown to be this account's.
// Only an older version's mark can differ by the company's name alone.
func (r *Reader) otherAccount() error {
	whose, step := "belongs to another account or app than the one that is signed in now", "If the sign-in is right"
	if r.s.Person == "" {
		whose = "was written by an older version for another account or app, or under another name of the company"
		step = "If only the company's name was changed, set the key holder back to the old one and restart the service once; after that it can be changed. If the account or the app is a new one"
	}
	return &lack{"the state file is another account's", fmt.Sprintf("The state file %s %s, so no message from Teams is read. "+
		"%s, move that file away and restart the service; what people wrote before that restart does not come in", r.path, whose, step)}
}

// ours says that an id is the box's company. Capital letters say nothing.
func (r *Reader) ours(id string) bool { return r.company != "" && strings.EqualFold(id, r.company) }

// The checks that compare with the box's company.
const (
	notOurs      = "company not ours"
	tokenCompany = "token company"
	tokenIssuer  = "token issuer or version"
)
