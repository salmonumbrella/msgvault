package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// SendReceipt identifies the sent message for subsequent archive sync.
type SendReceipt struct {
	MessageID string `json:"id"`
	ThreadID  string `json:"threadId"`
}

// SendMessage submits an already authorized and admitted MIME envelope once.
// Sending is deliberately outside DraftAPI.
func (c *Client) SendMessage(ctx context.Context, raw []byte, threadID string) (*SendReceipt, error) {
	if len(raw) == 0 {
		return nil, classifyDraftWrite(errors.New("missing message MIME"))
	}
	body, err := json.Marshal(draftMessageJSON{
		Raw: base64.URLEncoding.EncodeToString(raw), ThreadID: threadID,
	}, json.Deterministic(true))
	if err != nil {
		return nil, classifyDraftWrite(err)
	}
	return c.send(ctx, OpMessagesSend, "/users/"+c.userID+"/messages/send", body)
}

// SendDraft checks that Gmail still holds the admitted revision. Gmail has
// no atomic compare-and-send, so supply the reviewed MIME even after matching
// the draft, preventing a concurrent edit from changing what is delivered.
func (c *Client) SendDraft(ctx context.Context, reviewed Draft) (*SendReceipt, error) {
	msg := reviewed.Message
	if strings.TrimSpace(reviewed.ID) == "" || strings.TrimSpace(msg.ID) == "" ||
		strings.TrimSpace(msg.ThreadID) == "" || len(msg.Raw) == 0 {
		return nil, classifyDraftWrite(errors.New("incomplete reviewed draft"))
	}
	current, err := c.GetDraft(ctx, reviewed.ID)
	if err != nil {
		return nil, classifyDraftWrite(err)
	}
	if current.Message.ID != msg.ID || current.Message.ThreadID != msg.ThreadID ||
		!bytes.Equal(current.Message.Raw, msg.Raw) {
		return nil, &DraftWriteError{State: DraftStateRejected, Code: "draft_changed"}
	}
	body, err := marshalDraftRequest(reviewed.ID, msg.Raw, msg.ThreadID)
	if err != nil {
		return nil, classifyDraftWrite(err)
	}
	return c.send(ctx, OpDraftsSend, "/users/"+c.userID+"/drafts/send", body)
}

func (c *Client) send(ctx context.Context, op Operation, path string, body []byte) (*SendReceipt, error) {
	data, err := c.request(ctx, op, http.MethodPost, path, body)
	if err != nil {
		if op == OpMessagesSend {
			if _, missing := errors.AsType[*NotFoundError](err); missing {
				return nil, &DraftWriteError{State: DraftStateRejected, Code: "provider_rejected", Err: err}
			}
		}
		return nil, classifyDraftWrite(err)
	}
	var receipt SendReceipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		return nil, classifyDraftWrite(fmt.Errorf("%w: parse send receipt: %w", errWriteOutcomeUnknown, err))
	}
	if strings.TrimSpace(receipt.MessageID) == "" || strings.TrimSpace(receipt.ThreadID) == "" {
		return nil, classifyDraftWrite(fmt.Errorf("%w: incomplete send receipt", errWriteOutcomeUnknown))
	}
	return &receipt, nil
}
