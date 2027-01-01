package fastmail

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var (
	ErrSubmissionRejected = errors.New("fastmail: submission rejected")
	ErrSubmissionUnknown  = errors.New("fastmail: submission outcome unknown")
)

// ApprovedEmail pins the verified account, identity and reviewed server email.
// Addresses are bare addr-specs in header order.
type ApprovedEmail struct {
	AccountID, IdentityID, EmailID, BlobID string
	From                                   string
	To, Cc, Bcc                            []string
}

type SubmissionResult struct {
	EmailID, SubmissionID string
}

// Submitter uses a separately supplied mail and submission token.
type Submitter struct{ client *Client }

func NewSubmitter(sendToken string, httpClient *http.Client) *Submitter {
	return &Submitter{client: NewClient(sendToken, httpClient)}
}

// ParseAddress removes local-part quotes. Check that the quoted form
// occupies the entire mailbox, without a display name or trailing comment.
var quotedMailbox = regexp.MustCompile(`^"(?:[^"\\]|\\.)+"@[^@()<>[:space:]]+$`)

func bareAddress(raw string) bool {
	parsed, err := mail.ParseAddress(raw)
	return err == nil && (parsed.Address == raw || quotedMailbox.MatchString(raw))
}

func (a ApprovedEmail) create() (submission, error) {
	for _, id := range []string{a.AccountID, a.IdentityID, a.EmailID, a.BlobID} {
		if strings.TrimSpace(id) == "" {
			return submission{}, errors.New("missing approved JMAP identifier")
		}
	}
	if !bareAddress(a.From) || strings.Contains(a.From, "*") {
		return submission{}, errors.New("invalid approved From")
	}
	item := submission{IdentityID: a.IdentityID, EmailID: a.EmailID}
	item.Envelope.MailFrom = address{Email: a.From}
	seen := make(map[string]bool)
	for _, field := range [][]string{a.To, a.Cc, a.Bcc} {
		for _, recipient := range field {
			if !bareAddress(recipient) {
				return submission{}, errors.New("invalid approved recipient")
			}
			if !seen[recipient] {
				seen[recipient] = true
				item.Envelope.RcptTo = append(item.Envelope.RcptTo, address{Email: recipient})
			}
		}
	}
	if len(seen) == 0 {
		return submission{}, errors.New("missing approved recipients")
	}
	return item, nil
}

// Submit sends an existing immutable email once. It does not check mutable
// draft membership. On ErrSubmissionUnknown, reconcile before attempting another send.
func (s *Submitter) Submit(ctx context.Context, a ApprovedEmail) (SubmissionResult, error) {
	if err := ctx.Err(); err != nil {
		return SubmissionResult{}, err
	}
	if strings.TrimSpace(s.client.apiToken) == "" {
		return SubmissionResult{}, errors.New("missing Fastmail submission token")
	}
	item, err := a.create()
	if err != nil {
		return SubmissionResult{}, err
	}
	using := []string{CoreCapability, MailCapability, SubmissionCapability}
	endpoint, err := s.submissionEndpoint(ctx, a.AccountID, using)
	if err != nil {
		return SubmissionResult{}, err
	}
	if err := s.verifyEmail(ctx, endpoint, using, a); err != nil {
		return SubmissionResult{}, err
	}

	method := methodExpectation{
		method: "EmailSubmission/set", callID: "submit", accountID: a.AccountID,
		create: map[string]submission{"send": item},
	}
	methods := []methodExpectation{method}
	body, err := buildJMAPRequest(using, methods)
	if err != nil {
		return SubmissionResult{}, errors.New("encode JMAP submission")
	}
	if err := ctx.Err(); err != nil {
		return SubmissionResult{}, err
	}
	response, err := s.client.callMethods(ctx, endpoint, body, methods)
	if err != nil {
		return SubmissionResult{}, ErrSubmissionUnknown
	}
	return submissionOutcome(response, method, a.EmailID)
}

func (s *Submitter) submissionEndpoint(ctx context.Context, accountID string, using []string) (*url.URL, error) {
	endpoint, err := parseEndpoint(s.client.sessionURL)
	if err != nil {
		return nil, err
	}
	session, err := s.client.fetchSession(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	account, ok := session.Accounts[accountID]
	if !ok || account.IsReadOnly == nil || *account.IsReadOnly {
		return nil, errors.New("approved Fastmail account unavailable or read-only")
	}
	for _, capability := range using {
		if session.Capabilities[capability].Kind() != '{' || (capability != CoreCapability && account.AccountCapabilities[capability].Kind() != '{') {
			return nil, &CapabilityError{Capability: capability}
		}
	}
	if session.APIURL == "" {
		return nil, errors.New("missing JMAP API endpoint")
	}
	return resolveAPIURL(endpoint, session.APIURL)
}

func (s *Submitter) verifyEmail(ctx context.Context, endpoint *url.URL, using []string, a ApprovedEmail) error {
	methods := []methodExpectation{
		{method: "Identity/get", callID: identityCallID, accountID: a.AccountID, ids: []string{a.IdentityID}, properties: []string{"id", "email"}},
		{method: "Email/get", callID: "email", accountID: a.AccountID, ids: []string{a.EmailID}, properties: []string{"id", "blobId", "from", "to", "cc", "bcc"}},
	}
	body, err := buildJMAPRequest(using, methods)
	if err != nil {
		return errors.New("encode JMAP submission checks")
	}
	response, err := s.client.callMethods(ctx, endpoint, body, methods)
	if err != nil {
		return err
	}
	if len(response.MethodResponses) != len(methods) {
		return errors.New("invalid JMAP submission checks")
	}
	sender, err := singleResult[identity](response.MethodResponses[0], methods[0])
	if err != nil || sender.ID != a.IdentityID || sender.Email != a.From {
		return errors.New("approved Fastmail identity unavailable")
	}
	email, err := singleResult[serverEmail](response.MethodResponses[1], methods[1])
	matches := func(got address, want string) bool { return got.Email == want }
	if err != nil || email.ID != a.EmailID || email.BlobID != a.BlobID ||
		len(email.From) != 1 || email.From[0].Email != a.From ||
		!slices.EqualFunc(email.To, a.To, matches) || !slices.EqualFunc(email.Cc, a.Cc, matches) || !slices.EqualFunc(email.Bcc, a.Bcc, matches) {
		return errors.New("fastmail: email does not match approval")
	}
	return nil
}

func singleResult[T any](raw jsontext.Value, method methodExpectation) (T, error) {
	name, args, id, err := decodeMethod(raw)
	var result getResponse[T]
	if err != nil || name != method.method || id != method.callID || json.Unmarshal(args, &result) != nil ||
		result.AccountID != method.accountID || len(result.List) != 1 || len(result.NotFound) != 0 {
		var zero T
		return zero, errors.New("invalid JMAP get result")
	}
	return result.List[0], nil
}

// RFC 8620 §1.2 defines the Id wire type.
var jmapID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

func submissionOutcome(response jmapResponse, method methodExpectation, emailID string) (SubmissionResult, error) {
	if len(response.MethodResponses) != 1 {
		return SubmissionResult{}, ErrSubmissionUnknown
	}
	name, args, id, err := decodeMethod(response.MethodResponses[0])
	if err != nil || id != method.callID {
		return SubmissionResult{}, ErrSubmissionUnknown
	}
	var result struct {
		Type      string         `json:"type"`
		AccountID jsontext.Value `json:"accountId"`
		Created   map[string]struct {
			ID      string         `json:"id"`
			EmailID jsontext.Value `json:"emailId"`
		} `json:"created"`
		NotCreated   map[string]jsontext.Value `json:"notCreated"`
		Updated      map[string]jsontext.Value `json:"updated"`
		NotUpdated   map[string]jsontext.Value `json:"notUpdated"`
		Destroyed    []string                  `json:"destroyed"`
		NotDestroyed map[string]jsontext.Value `json:"notDestroyed"`
	}
	if json.Unmarshal(args, &result) != nil || len(result.Updated)+len(result.NotUpdated)+len(result.Destroyed)+len(result.NotDestroyed) != 0 {
		return SubmissionResult{}, ErrSubmissionUnknown
	}
	// Method errors may omit accountId, but an explicit account must match.
	var accountID string
	if name != "error" || result.AccountID != nil {
		if json.Unmarshal(result.AccountID, &accountID) != nil || accountID != method.accountID {
			return SubmissionResult{}, ErrSubmissionUnknown
		}
	}
	if name == "error" && definiteRejection(result.Type) && len(result.Created)+len(result.NotCreated) == 0 {
		return SubmissionResult{}, ErrSubmissionRejected
	}
	if name != method.method || result.Type != "" ||
		len(result.Created)+len(result.NotCreated) != 1 {
		return SubmissionResult{}, ErrSubmissionUnknown
	}
	if created := result.Created["send"]; jmapID.MatchString(created.ID) {
		var echoed string
		if created.EmailID != nil && (json.Unmarshal(created.EmailID, &echoed) != nil || echoed != emailID) {
			return SubmissionResult{}, ErrSubmissionUnknown
		}
		return SubmissionResult{EmailID: emailID, SubmissionID: created.ID}, nil
	}
	if definiteRejection(methodErrorType(result.NotCreated["send"])) {
		return SubmissionResult{}, ErrSubmissionRejected
	}
	return SubmissionResult{}, ErrSubmissionUnknown
}

// RFC 8620 allows some changes to have taken effect on serverPartialFail.
func definiteRejection(kind string) bool {
	return kind != "" && strings.TrimSpace(kind) == kind && kind != "serverPartialFail"
}
