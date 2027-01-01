package cmd

import (
	"context"

	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/store"
)

var _ directory.ContactRouteStore = (*storeAPIAdapter)(nil)

func (a *storeAPIAdapter) FindContactCandidatesContext(ctx context.Context, q store.ContactCandidateQuery) (*store.ContactCandidatePage, error) {
	return a.store.FindContactCandidatesContext(ctx, q)
}
func (a *storeAPIAdapter) GetPersonMessagingRoutesContext(ctx context.Context, q store.PersonMessagingRouteQuery) (*store.PersonMessagingRoutesPage, error) {
	return a.store.GetPersonMessagingRoutesContext(ctx, q)
}
func (a *storeAPIAdapter) GetDeliveryPolicyContext(ctx context.Context, q store.DeliveryPolicyQuery) (*store.DeliveryPolicyState, error) {
	return a.store.GetDeliveryPolicyContext(ctx, q)
}
func (a *storeAPIAdapter) SetDeliveryPolicyContext(ctx context.Context, w store.DeliveryPolicyWrite) (*store.DeliveryPolicyReceipt, error) {
	return a.store.SetDeliveryPolicyContext(ctx, w)
}
func (a *storeAPIAdapter) ClearDeliveryPolicyContext(ctx context.Context, w store.DeliveryPolicyWrite) (*store.DeliveryPolicyReceipt, error) {
	return a.store.ClearDeliveryPolicyContext(ctx, w)
}

var _ directory.PersonArchiveStore = (*storeAPIAdapter)(nil)

func (a *storeAPIAdapter) GetPersonArchiveContext(ctx context.Context, personID int64) (*store.PersonArchive, error) {
	return a.store.GetPersonArchiveContext(ctx, personID)
}

func (a *storeAPIAdapter) SetPersonArchiveContext(ctx context.Context, personID int64, archived bool) (*store.PersonArchive, error) {
	return a.store.SetPersonArchiveContext(ctx, personID, archived)
}

func (a *storeAPIAdapter) SetPeopleArchiveContext(ctx context.Context, personIDs []int64, archived bool) ([]int64, error) {
	return a.store.SetPeopleArchiveContext(ctx, personIDs, archived)
}

var _ directory.PersonGroupStore = (*storeAPIAdapter)(nil)

func (a *storeAPIAdapter) ListPersonGroupsContext(ctx context.Context) ([]store.PersonGroup, error) {
	return a.store.ListPersonGroupsContext(ctx)
}

func (a *storeAPIAdapter) CreatePersonGroupContext(ctx context.Context, name, icon string) (*store.PersonGroup, error) {
	return a.store.CreatePersonGroupContext(ctx, name, icon)
}

func (a *storeAPIAdapter) ReorderPersonGroupsContext(ctx context.Context, groupIDs []int64) ([]store.PersonGroup, error) {
	return a.store.ReorderPersonGroupsContext(ctx, groupIDs)
}

func (a *storeAPIAdapter) PatchPersonGroupContext(ctx context.Context, groupID int64, name, icon *string) (*store.PersonGroup, error) {
	return a.store.PatchPersonGroupContext(ctx, groupID, name, icon)
}

func (a *storeAPIAdapter) DeletePersonGroupContext(ctx context.Context, groupID int64) error {
	return a.store.DeletePersonGroupContext(ctx, groupID)
}

func (a *storeAPIAdapter) AddPersonGroupMembersContext(ctx context.Context, groupID int64, personIDs []int64) ([]int64, error) {
	return a.store.AddPersonGroupMembersContext(ctx, groupID, personIDs)
}

func (a *storeAPIAdapter) RemovePersonGroupMembersContext(ctx context.Context, groupID int64, personIDs []int64) ([]int64, error) {
	return a.store.RemovePersonGroupMembersContext(ctx, groupID, personIDs)
}

func (a *storeAPIAdapter) ListPersonGroupsForPersonContext(ctx context.Context, personID int64) ([]store.PersonGroup, error) {
	return a.store.ListPersonGroupsForPersonContext(ctx, personID)
}
