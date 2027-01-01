package cmd

import (
	"context"
	"go.kenn.io/msgvault/internal/store"
)

func (a *storeAPIAdapter) ImportPeopleContext(ctx context.Context, in store.PersonImportInput, preview bool) (*store.PersonImport, error) {
	return a.store.ImportPeopleContext(ctx, in, preview)
}
func (a *storeAPIAdapter) ListPersonImportsContext(ctx context.Context) ([]store.PersonImport, error) {
	return a.store.ListPersonImportsContext(ctx)
}
func (a *storeAPIAdapter) GetPersonImportContext(ctx context.Context, id int64) (*store.PersonImport, error) {
	return a.store.GetPersonImportContext(ctx, id)
}
