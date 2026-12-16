package beeper

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/apiimport"
	"go.kenn.io/msgvault/internal/store"
)

// SendTargetCandidate identifies evidence by local point ID, never its value.
type SendTargetCandidate struct {
	UserID  string                   `json:"user_id,omitempty"`
	Reason  string                   `json:"reason"`
	PointID int64                    `json:"point_id,omitzero"`
	Kind    store.ContactAddressKind `json:"kind,omitempty"`
}

type SendTarget struct {
	Status         string                `json:"status"`
	Reason         string                `json:"reason,omitempty"`
	StartRequested string                `json:"start_requested"`
	ChatID         string                `json:"chat_id,omitempty"`
	Candidates     []SendTargetCandidate `json:"candidates"`
}

var ErrAccountNotConnected = errors.New("account_not_connected")

// ProveAccountNetwork checks the account binding and returns its bridge network.
// A failed lookup must not silently exclude an account from the ambiguity check.
func (c *Client) ProveAccountNetwork(ctx context.Context, accountID string) (*Account, string, error) {
	account, err := c.withoutRedirects().GetAccount(ctx, accountID)
	if err != nil {
		return nil, "", errors.New("account lookup failed")
	}
	if failure := accountRouteProofFailure(account, accountID); failure != "" {
		if failure == "account_not_connected" {
			return account, routeNetwork(account), ErrAccountNotConnected
		}
		return nil, "", errors.New(failure)
	}
	return account, routeNetwork(account), nil
}

// Never let a national number acquire a guessed country code, including on
// the curated side: stored normalized numbers can already contain a guess.
func targetIdentifier(kind store.ContactAddressKind, raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	var value string
	var err error
	switch kind {
	case store.ContactAddressPhone:
		value, err = apiimport.NormalizePhone("phone", raw)
	case store.ContactAddressEmail:
		value, err = apiimport.NormalizeEmail("email", raw)
	default:
		return "", "identifier_mismatch"
	}
	if err != nil || value == "" {
		return "", "identifier_mismatch"
	}
	return value, ""
}

func matchTarget(user User, selfID string, kind store.ContactAddressKind, value string) string {
	switch {
	case user.IsSelf || user.ID == selfID:
		return "self"
	case user.CannotMessage:
		return "cannot_message"
	}
	raw := user.PhoneNumber
	if kind == store.ContactAddressEmail {
		raw = user.Email
	}
	got, reason := targetIdentifier(kind, raw)
	if reason != "" {
		return reason
	}
	if got != value {
		return "identifier_mismatch"
	}
	return "matched"
}

// A user can recur in several searches. A self or messaging veto always
// wins; retain every equally strong match for live verification.
func candidateRank(reason string) int {
	return slices.Index([]string{"identifier_mismatch", "matched", "cannot_message", "self"}, reason)
}

// ResolveSendTarget opens at most one DM. Only a verified live roster can
// produce a chat ID. Even on error the caller must surface the start receipt.
func (c *Client) ResolveSendTarget(ctx context.Context, account *Account, points []store.PersonContactPoint) (SendTarget, error) {
	out := SendTarget{Status: "no_match", StartRequested: "no", Candidates: []SendTargetCandidate{}}
	byID := make(map[string][]SendTargetCandidate)
	values := make(map[int64]string)
	searched := make(map[string][]User)
	for _, point := range points {
		kind, id := point.AddressKind, point.Envelope.ID
		value, reason := targetIdentifier(kind, point.OriginalValue)
		if reason != "" {
			out.Candidates = append(out.Candidates, SendTargetCandidate{PointID: id, Kind: kind, Reason: reason})
			continue
		}
		values[id] = value
		users, ok := searched[value]
		if !ok {
			var err error
			users, err = c.SearchContacts(ctx, account.AccountID, value)
			if err != nil {
				return out, err
			}
			searched[value] = users
		}
		for _, user := range users {
			if strings.TrimSpace(user.ID) == "" {
				return out, errors.New("missing contact ID")
			}
			reason := matchTarget(user, account.User.ID, kind, value)
			previous := byID[user.ID]
			if len(previous) > 0 && candidateRank(reason) < candidateRank(previous[0].Reason) {
				continue
			}
			candidate := SendTargetCandidate{UserID: user.ID, Reason: reason}
			if reason == "matched" {
				candidate.PointID, candidate.Kind = id, kind
			}
			if len(previous) == 0 || candidateRank(reason) > candidateRank(previous[0].Reason) {
				previous = nil
			}
			if !slices.Contains(previous, candidate) {
				byID[user.ID] = append(previous, candidate)
			}
		}
	}
	for _, candidates := range byID {
		out.Candidates = append(out.Candidates, candidates...)
	}
	slices.SortFunc(out.Candidates, func(a, b SendTargetCandidate) int {
		return cmp.Or(cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.PointID, b.PointID))
	})
	var match SendTargetCandidate
	for _, candidate := range out.Candidates {
		if candidate.Reason == "matched" {
			if match.UserID != "" && match.UserID != candidate.UserID {
				out.Status = "ambiguous"
				return out, nil
			}
			if match.UserID == "" {
				match = candidate
			}
		}
	}
	if match.UserID == "" {
		return out, nil
	}
	out.Status, out.StartRequested = "chat_unverified", "unknown"
	chatID, err := c.StartChat(ctx, account.AccountID, match.UserID)
	if err != nil {
		if failure, ok := errors.AsType[*WriteError](err); ok {
			if failure.Status >= http.StatusMultipleChoices && failure.Status < http.StatusInternalServerError && failure.Status != http.StatusRequestTimeout {
				out.StartRequested = "no"
			}
		} else {
			out.StartRequested = "no"
		}
		return out, err
	}
	out.StartRequested = "yes"
	chat, err := c.withoutRedirects().GetChat(ctx, chatID)
	if err != nil {
		return out, errors.New("chat lookup failed")
	}
	out.Reason = verifyTargetChat(chat, chatID, account, match.UserID, out.Candidates, values)
	if out.Reason == "" {
		out.Status, out.ChatID = "resolved", chatID
	}
	return out, nil
}

func verifyTargetChat(chat *Chat, chatID string, account *Account, userID string, candidates []SendTargetCandidate, values map[int64]string) string {
	roster := chat.Participants
	switch {
	case chat.ID != chatID || chat.AccountID != account.AccountID:
		return "provider_identity_mismatch"
	case !chat.IsDirect():
		return "chat_not_direct"
	case chat.Merge != nil:
		return "chat_merged"
	case roster.HasMore || roster.Total != len(roster.Items):
		return "roster_incomplete"
	}
	found := false
	for _, member := range roster.Items {
		if member.IsSelf {
			if member.ID == userID {
				return "self"
			}
			continue
		}
		if found || member.ID != userID {
			return "participant_mismatch"
		}
		verified := false
		for i := range candidates {
			candidate := &candidates[i]
			if candidate.UserID != userID || candidate.Reason != "matched" {
				continue
			}
			reason := matchTarget(member.User, account.User.ID, candidate.Kind, values[candidate.PointID])
			if reason == "self" || reason == "cannot_message" {
				return reason
			}
			if reason == "matched" {
				verified = true
			} else {
				candidate.Reason = reason
			}
		}
		if !verified {
			return "identifier_mismatch"
		}
		found = true
	}
	if !found {
		return "participant_mismatch"
	}
	return ""
}
