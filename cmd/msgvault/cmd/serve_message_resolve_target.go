package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/clirun"
	"go.kenn.io/msgvault/internal/sourceops"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

type resolveTargetOutput struct {
	beeper.SendTarget
	PersonUID string   `json:"person_uid"`
	Network   string   `json:"network"`
	SourceID  int64    `json:"source_id,omitzero"`
	Accounts  []string `json:"accounts,omitempty"`
}

func parseResolveTargetArgs(args []string) (resolveTargetIntent, error) {
	var intent resolveTargetIntent
	flags := clirun.NewFlagSet()
	intent.flags(flags)
	if !api.IsCLIRunMessageResolveTarget(args) || clirun.Parse(flags, args[2:]) != nil || flags.NArg() != 0 ||
		intent.network == "" || (flags.Changed("account") && strings.TrimSpace(intent.account) == "") ||
		store.ValidatePersonMessagingRouteQuery(store.PersonMessagingRouteQuery{PersonUID: intent.personUID, Network: intent.network}) != nil {
		return intent, draftReplyError("invalid_args", errors.New("invalid resolve-target arguments"))
	}
	return intent, nil
}

func (a *storeAPIAdapter) targetSources(ctx context.Context, account string) ([]*store.Source, bool, error) {
	var sources []*store.Source
	if account != "" {
		source, err := sourceops.ResolveExactOneContext(ctx, a.store, sourceops.Selector{Account: account, SourceType: "beeper"})
		if err != nil {
			return nil, false, draftReplyError("invalid_source", errors.New("cannot select Beeper account"))
		}
		sources = []*store.Source{source}
	} else {
		var err error
		sources, err = a.store.ListSourcesContext(ctx, "beeper")
		if err != nil {
			return nil, false, draftReplyError("provider_unavailable", err)
		}
	}
	total := len(sources)
	sources = slices.DeleteFunc(sources, func(s *store.Source) bool {
		return authorizeDraftPolicy("beeper", a.beeperDraftPolicy, s.ID, s.SourceType) != nil
	})
	if len(sources) == 0 {
		return nil, false, draftReplyError("draft_disabled", errors.New("no enabled Beeper draft grant"))
	}
	return sources, len(sources) < total, nil
}

func (a *storeAPIAdapter) runCLIMessageResolveTarget(ctx context.Context, req api.CLIRunRequest, emit func(api.CLIRunEvent) error) error {
	if req.Grant != nil {
		return draftReplyNotPermitted(errors.New("resolving send targets is owner only"))
	}
	intent, err := parseResolveTargetArgs(req.Args)
	if err != nil {
		return err
	}
	sources, omitted, err := a.targetSources(ctx, intent.account)
	if err != nil {
		return err
	}
	uid, points, err := a.store.ResolveMessagingPersonContactPointsContext(ctx, intent.personUID)
	switch {
	case errors.Is(err, store.ErrPersonUIDGone):
		return draftReplyError("person_uid_gone", err)
	case errors.Is(err, store.ErrPersonNotFound):
		return draftReplyError("person_not_found", err)
	case err != nil:
		return draftReplyError("provider_unavailable", err)
	}
	client, err := a.beeperDraftClient()
	if err != nil {
		return err
	}
	out := resolveTargetOutput{PersonUID: uid, Network: intent.network, SendTarget: beeper.SendTarget{Candidates: []beeper.SendTargetCandidate{}}}
	out.StartRequested = "no"
	var selected *beeper.Account
	disconnected := false
	for _, source := range sources {
		account, network, err := client.ProveAccountNetwork(ctx, source.Identifier)
		if errors.Is(err, beeper.ErrAccountNotConnected) {
			disconnected = disconnected || network == intent.network
			continue
		}
		if err != nil {
			return draftReplyError("provider_unavailable", err)
		}
		if network == intent.network {
			selected, out.SourceID = account, source.ID
			out.Accounts = append(out.Accounts, account.AccountID)
		}
	}
	switch len(out.Accounts) {
	case 0:
		if disconnected {
			return draftReplyError("provider_unavailable", beeper.ErrAccountNotConnected)
		}
		if omitted {
			return draftReplyError("draft_disabled", errors.New("some Beeper accounts lack a draft grant"))
		}
		return draftReplyError("network_mismatch", errors.New("no enabled account on the requested network"))
	case 1:
		out.Accounts = nil
		out.SendTarget, err = client.ResolveSendTarget(ctx, selected, points)
	default:
		out.Status, out.SourceID = "account_ambiguous", 0
		slices.Sort(out.Accounts)
	}
	if err != nil {
		if out.StartRequested == "no" {
			if _, ok := errors.AsType[*beeper.WriteError](err); ok {
				_ = emitResolveTarget(emit, cliStreamStderr, intent.json, out)
			}
			return draftReplyError(beeperSendFailureCode(err, false), err)
		}
		_ = emitResolveTarget(emit, cliStreamStderr, intent.json, out)
		if out.StartRequested == "unknown" {
			return draftReplyError("remote_unknown", err)
		}
		return draftReplyError("provider_unavailable", err)
	}
	if err := emitResolveTarget(emit, cliStreamStdout, intent.json, out); err != nil {
		return draftReplyError("output_failed", err)
	}
	return nil
}

func emitResolveTarget(emit func(api.CLIRunEvent) error, stream string, asJSON bool, out resolveTargetOutput) error {
	if emit == nil {
		return nil
	}
	if asJSON {
		data, err := json.Marshal(out)
		if err != nil {
			return err
		}
		return emit(api.CLIRunEvent{Type: stream, Data: string(data) + "\n"})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "status: %s\nperson: %s\nnetwork: %s\nstart_requested: %s\n", out.Status, textutil.SanitizeTerminal(out.PersonUID), out.Network, out.StartRequested)
	if out.StartRequested != "no" {
		b.WriteString("Beeper may have created a chat. No message or invitation was sent.\n")
	}
	if out.Reason != "" {
		fmt.Fprintf(&b, "reason: %s\n", out.Reason)
	}
	for _, account := range out.Accounts {
		fmt.Fprintf(&b, "account: %s\n", textutil.SanitizeTerminal(account))
	}
	if out.SourceID != 0 {
		fmt.Fprintf(&b, "source_id: %d\n", out.SourceID)
	}
	if out.ChatID != "" {
		fmt.Fprintf(&b, "chat_id: %s\n", textutil.SanitizeTerminal(out.ChatID))
	}
	for _, candidate := range out.Candidates {
		fmt.Fprintf(&b, "%s %s", candidate.Reason, textutil.SanitizeTerminal(candidate.UserID))
		if candidate.PointID != 0 {
			fmt.Fprintf(&b, " %s point %d", candidate.Kind, candidate.PointID)
		}
		b.WriteByte('\n')
	}
	return emit(api.CLIRunEvent{Type: stream, Data: b.String()})
}
