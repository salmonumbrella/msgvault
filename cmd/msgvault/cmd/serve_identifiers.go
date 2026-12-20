package cmd

import (
	"context"

	"go.kenn.io/msgvault/internal/identifiers"
)

func (a *storeAPIAdapter) IdentifierHistoryContext(ctx context.Context, messageID, personID int64, kind string) (identifiers.History, error) {
	return a.store.IdentifierHistoryContext(ctx, messageID, personID, kind)
}
func (a *storeAPIAdapter) ReviewIdentifierContext(ctx context.Context, id int64, evidence, decision string) error {
	return a.store.ReviewIdentifierContext(ctx, id, evidence, decision)
}
func (a *storeAPIAdapter) BackfillIdentifiersContext(ctx context.Context) (bool, error) {
	return a.store.BackfillIdentifiersContext(ctx)
}
