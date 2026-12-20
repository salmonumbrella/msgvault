package msmail

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"

	msgmime "go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/msgraph"
)

type DraftReceipt struct {
	ID        string `json:"id"`
	ChangeKey string `json:"changeKey"`
	IsDraft   bool   `json:"isDraft"`
}

type draftAddress struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}
type draftRecipient struct {
	EmailAddress draftAddress `json:"emailAddress"`
}

func draftRecipients(addresses []msgmime.Address) []draftRecipient {
	out := make([]draftRecipient, len(addresses))
	for i, a := range addresses {
		out[i].EmailAddress = draftAddress{Name: a.Name, Address: a.Email}
	}
	return out
}

// CreateDraft saves a validated compose envelope in the signed-in mailbox.
// Graph supplies the sender. Never replay an ambiguous create.
func (c *Client) CreateDraft(ctx context.Context, m *msgmime.Message) (DraftReceipt, error) {
	raw, err := c.SendNoRetry(ctx, http.MethodPost, "/me/messages", map[string]any{
		"subject": m.Subject, "body": map[string]string{"contentType": "Text", "content": m.BodyText},
		"toRecipients": draftRecipients(m.To), "ccRecipients": draftRecipients(m.Cc), "bccRecipients": draftRecipients(m.Bcc),
	}, "")
	if err != nil {
		return DraftReceipt{}, err
	}
	var receipt DraftReceipt
	if json.Unmarshal(raw, &receipt) != nil || !receipt.IsDraft || strings.TrimSpace(receipt.ID) == "" || strings.TrimSpace(receipt.ChangeKey) == "" {
		return DraftReceipt{}, errors.New("Graph did not confirm draft creation")
	}
	return receipt, nil
}

// DraftRejected distinguishes definite failures from a possibly accepted POST.
func DraftRejected(err error) bool {
	if errors.Is(err, msgraph.ErrNotSent) {
		return true
	}
	var status int
	if api, ok := errors.AsType[*msgraph.APIError](err); ok {
		status = api.StatusCode
	} else if failure, ok := errors.AsType[*msgraph.StatusError](err); ok {
		status = failure.StatusCode
	}
	if status != 0 {
		return status >= 400 && status < 500 && status != http.StatusRequestTimeout
	}
	_, throttled := errors.AsType[*msgraph.ThrottledError](err)
	return throttled || errors.Is(err, msgraph.ErrUnauthorized) || errors.Is(err, msgraph.ErrForbidden) || errors.Is(err, msgraph.ErrNotFound) || errors.Is(err, msgraph.ErrGone) || errors.Is(err, msgraph.ErrPreconditionFailed)
}
