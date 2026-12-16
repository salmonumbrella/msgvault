package beeper

import (
	"cmp"
	"context"
	"errors"
	"maps"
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

// ProveAccountNetwork checks the account binding and returns its bridge network.
// A failed lookup must not silently exclude an account from the ambiguity check.
func (c *Client) ProveAccountNetwork(ctx context.Context, accountID string) (*Account, string, error) {
	account, err := c.withoutRedirects().GetAccount(ctx, accountID)
	if err != nil {
		return nil, "", errors.New("account lookup failed")
	}
	if failure := accountRouteProofFailure(account, accountID); failure != "" {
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
		if raw != "" && !strings.HasPrefix(raw, "+") && !strings.HasPrefix(raw, "00") {
			return "", "identifier_ambiguous_region"
		}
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
// wins. Keep the first equally strong point in the store's preference order.
func candidateRank(reason string) int {
	return slices.Index([]string{"identifier_mismatch", "identifier_ambiguous_region", "matched", "cannot_message", "self"}, reason)
}

// ResolveSendTarget opens at most one DM. Only a verified live roster can
// produce a chat ID. Even on error the caller must surface the start receipt.
func (c *Client) ResolveSendTarget(ctx context.Context, account *Account, points []store.PersonContactPoint) (SendTarget, error) {
	out := SendTarget{Status: "no_match", StartRequested: "no"}
	byID := make(map[string]SendTargetCandidate)
	values := make(map[int64]string)
	searched := make(map[string]bool)
	for _, point := range points {
		kind, id := point.AddressKind, point.Envelope.ID
		value, reason := targetIdentifier(kind, point.OriginalValue)
		if reason != "" {
			out.Candidates = append(out.Candidates, SendTargetCandidate{PointID: id, Kind: kind, Reason: reason})
			continue
		}
		if searched[value] {
			continue
		}
		searched[value], values[id] = true, value
		users, err := c.SearchContacts(ctx, account.AccountID, value)
		if err != nil {
			return out, err
		}
		for _, user := range users {
			if strings.TrimSpace(user.ID) == "" {
				return out, errors.New("missing contact ID")
			}
			reason := matchTarget(user, account.User.ID, kind, value)
			if candidateRank(reason) <= candidateRank(byID[user.ID].Reason) {
				continue
			}
			candidate := SendTargetCandidate{UserID: user.ID, Reason: reason}
			if reason == "matched" {
				candidate.PointID, candidate.Kind = id, kind
			}
			byID[user.ID] = candidate
		}
	}
	out.Candidates = slices.AppendSeq(out.Candidates, maps.Values(byID))
	slices.SortFunc(out.Candidates, func(a, b SendTargetCandidate) int {
		return cmp.Or(cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.PointID, b.PointID))
	})
	var match SendTargetCandidate
	for _, candidate := range out.Candidates {
		if candidate.Reason == "matched" {
			if match.UserID != "" {
				out.Status = "ambiguous"
				return out, nil
			}
			match = candidate
		}
	}
	if match.UserID == "" {
		return out, nil
	}
	out.Status, out.StartRequested = "chat_unverified", "unknown"
	chatID, err := c.StartChat(ctx, account.AccountID, match.UserID)
	if err != nil {
		return out, err
	}
	out.StartRequested = "yes"
	chat, err := c.withoutRedirects().GetChat(ctx, chatID)
	if err != nil {
		return out, errors.New("chat lookup failed")
	}
	out.Reason = verifyTargetChat(chat, chatID, account, match, values[match.PointID])
	if out.Reason == "" {
		out.Status, out.ChatID = "resolved", chatID
	}
	return out, nil
}

func verifyTargetChat(chat *Chat, chatID string, account *Account, match SendTargetCandidate, value string) string {
	roster := chat.Participants
	switch {
	case chat.ID != chatID || chat.AccountID != account.AccountID:
		return "provider_identity_mismatch"
	case !chat.IsDirect():
		return "chat_not_direct"
	case chat.Merge != nil || chat.MergedIntoChatID != "":
		return "chat_merged"
	case roster.HasMore || roster.Total != len(roster.Items):
		return "roster_incomplete"
	}
	found := false
	for _, member := range roster.Items {
		if member.IsSelf {
			if member.ID == match.UserID {
				return "self"
			}
			continue
		}
		if found || member.ID != match.UserID {
			return "participant_mismatch"
		}
		if reason := matchTarget(member.User, account.User.ID, match.Kind, value); reason != "matched" {
			return reason
		}
		found = true
	}
	if !found {
		return "participant_mismatch"
	}
	return ""
}
