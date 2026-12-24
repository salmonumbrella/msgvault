// Package personagenda projects live Kata tasks into virtual lists for durable
// Msgvault people. It stores no mutable task state locally.
package personagenda

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/taskclient"
)

const (
	PersonMetadataKey = "msgvault.person"
	ListMetadataKey   = "msgvault.list"
	DefaultList       = "agenda"
	MaxTasks          = 100
)

var (
	ErrUnsafePersonMetadata = errors.New("person metadata cannot be preserved safely")
	ErrUnsafeListMetadata   = errors.New("list metadata cannot be read safely")
	ErrPersonIdentity       = errors.New("person has no stable vCard UID for task linking")
	ErrIdentityLookup       = errors.New("person identity lookup failed")
)

type IdentityStore interface {
	ResolvePersonByVCardUIDContext(ctx context.Context, uid string) (*store.Person, error)
	ResolveRetiredPersonUIDContext(ctx context.Context, uid string) (*store.PersonUIDAlias, error)
	GetPersonContext(ctx context.Context, id int64) (*store.Person, error)
	ListPersonUIDsContext(ctx context.Context, personID int64) ([]string, error)
}

type TaskClient interface {
	ListPersonTasks(ctx context.Context, project, key, personUID string, limit int) ([]taskclient.KataTask, error)
	CreateTask(ctx context.Context, project, idempotencyKey string, create taskclient.KataCreate) (taskclient.KataTask, error)
	GetTask(ctx context.Context, project, taskID string) (taskclient.KataTask, error)
	MutateMetadata(ctx context.Context, project, taskID, revision string, metadata map[string]any) (taskclient.KataTask, error)
	MutateMetadataKey(ctx context.Context, project, taskID, key string, previous, value any) (taskclient.KataTask, error)
}

type State string

const (
	StateOpen      State = "open"
	StateCompleted State = "completed"
)

type Item struct {
	UID           string   `json:"uid"`
	Ref           string   `json:"ref"`
	QualifiedRef  string   `json:"qualified_ref"`
	Project       string   `json:"project"`
	Title         string   `json:"title"`
	Body          string   `json:"body,omitempty"`
	Revision      string   `json:"revision"`
	List          string   `json:"list"`
	Status        string   `json:"status"`
	State         State    `json:"state"`
	PriorityValue *int64   `json:"priority_value,omitempty"`
	Labels        []string `json:"labels"`
	Owner         string   `json:"owner,omitempty"`
	OtherPeople   []string `json:"other_people,omitempty"`
	WebURL        string   `json:"web_url,omitempty"`
}

type Result struct {
	Project    string   `json:"project"`
	PersonUID  string   `json:"person_uid"`
	PersonUIDs []string `json:"person_uids"`
	Items      []Item   `json:"items"`
	Truncated  bool     `json:"truncated"`
}

type CreateInput struct {
	Title, Body, List string
	PriorityValue     *int64
	Labels            []string
}

type UpdateInput struct{ List *string }

type Service struct {
	Tasks   TaskClient
	People  IdentityStore
	Project string
}

func (s Service) List(ctx context.Context, personID int64) (Result, error) {
	uids, err := s.personUIDs(ctx, personID)
	if err != nil {
		return Result{}, err
	}
	result := Result{Project: s.Project, PersonUID: uids[0], PersonUIDs: uids, Items: []Item{}}
	seen := make(map[string]bool)
queries:
	for _, uid := range uids {
		for _, key := range []string{PersonMetadataKey, AdditionalPersonKey(uid)} {
			tasks, err := s.Tasks.ListPersonTasks(ctx, s.Project, key, uid, MaxTasks+1)
			if err != nil {
				return Result{}, err
			}
			for _, task := range tasks {
				if task.Metadata[key] != uid || task.Status != "open" || seen[task.UID] {
					continue
				}
				if len(result.Items) == MaxTasks {
					result.Truncated = true
					break queries
				}
				item, err := itemFromTask(task)
				if err != nil {
					return Result{}, err
				}
				item.OtherPeople, err = s.otherPeople(ctx, task.Metadata, uids)
				if err != nil {
					return Result{}, err
				}
				seen[task.UID] = true
				result.Items = append(result.Items, item)
			}
		}
	}
	slices.SortStableFunc(result.Items, func(a, b Item) int {
		if cmp := strings.Compare(a.List, b.List); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Title, b.Title)
	})
	return result, nil
}

func (s Service) Create(ctx context.Context, personID int64, idempotencyKey string, input CreateInput) (Item, error) {
	uids, err := s.personUIDs(ctx, personID)
	if err != nil {
		return Item{}, err
	}
	list, err := NormalizeList(input.List)
	if err != nil {
		return Item{}, err
	}
	task, err := s.Tasks.CreateTask(ctx, s.Project, idempotencyKey, taskclient.KataCreate{
		Title: input.Title, Body: input.Body, PriorityValue: input.PriorityValue, Labels: input.Labels,
		Metadata: map[string]any{PersonMetadataKey: uids[0], ListMetadataKey: list},
	})
	if err != nil {
		return Item{}, err
	}
	return itemFromTask(task)
}

func (s Service) Link(ctx context.Context, personID int64, taskID, listName string) (Item, error) {
	uids, err := s.personUIDs(ctx, personID)
	if err != nil {
		return Item{}, err
	}
	list, err := NormalizeList(listName)
	if err != nil {
		return Item{}, err
	}
	task, err := s.Tasks.GetTask(ctx, s.Project, taskID)
	if err != nil {
		return Item{}, err
	}
	links, err := personLinks(task.Metadata, uids)
	if err != nil {
		return Item{}, err
	}
	key := PersonMetadataKey
	if _, ok := task.Metadata[key]; ok {
		key = AdditionalPersonKey(uids[0])
	}
	item, err := itemFromTask(task)
	if err != nil {
		return Item{}, err
	}
	listSpecified := strings.TrimSpace(listName) != ""
	if len(links) > 0 && (!listSpecified || item.List == list) {
		return item, nil
	}
	if !listSpecified {
		task, err = s.Tasks.MutateMetadataKey(ctx, s.Project, task.UID, key, nil, uids[0])
	} else {
		patch := map[string]any{ListMetadataKey: list}
		if len(links) == 0 {
			patch[key] = uids[0]
		}
		task, err = s.Tasks.MutateMetadata(ctx, s.Project, task.UID, task.Revision, patch)
	}
	if err != nil {
		return Item{}, err
	}
	return itemFromTask(task)
}

func (s Service) Update(ctx context.Context, personID int64, taskID string, input UpdateInput) (Item, error) {
	if input.List == nil {
		return Item{}, fmt.Errorf("%w: list is required", taskclient.ErrRequestRejected)
	}
	list, err := NormalizeList(*input.List)
	if err != nil {
		return Item{}, err
	}
	uids, err := s.personUIDs(ctx, personID)
	if err != nil {
		return Item{}, err
	}
	task, err := s.Tasks.GetTask(ctx, s.Project, taskID)
	if err != nil {
		return Item{}, err
	}
	links, err := personLinks(task.Metadata, uids)
	if err != nil {
		return Item{}, err
	}
	if len(links) == 0 {
		return Item{}, taskclient.ErrNotFound
	}
	if _, err := itemFromTask(task); err != nil {
		return Item{}, err
	}
	// The revision also guards the person link when changing its list.
	task, err = s.Tasks.MutateMetadata(ctx, s.Project, task.UID, task.Revision, map[string]any{ListMetadataKey: list})
	if err != nil {
		return Item{}, err
	}
	return itemFromTask(task)
}

func (s Service) Unlink(ctx context.Context, personID int64, taskID string) (Item, error) {
	uids, err := s.personUIDs(ctx, personID)
	if err != nil {
		return Item{}, err
	}
	task, err := s.Tasks.GetTask(ctx, s.Project, taskID)
	if err != nil {
		return Item{}, err
	}
	links, err := personLinks(task.Metadata, uids)
	if err != nil {
		return Item{}, err
	}
	item, err := itemFromTask(task)
	if err != nil {
		return Item{}, err
	}
	if len(links) == 0 {
		return item, nil
	}
	metadata := task.Metadata
	for _, key := range links {
		task, err = s.Tasks.MutateMetadataKey(ctx, s.Project, task.UID, key, metadata[key], nil)
		if err != nil {
			return Item{}, err
		}
	}
	return itemFromTask(task)
}

func (s Service) personUIDs(ctx context.Context, personID int64) ([]string, error) {
	if s.Tasks == nil || s.People == nil || strings.TrimSpace(s.Project) == "" {
		return nil, taskclient.ErrWrongProject
	}
	return PersonUIDs(ctx, s.People, personID)
}

// PersonUIDs returns a person's archive UIDs, canonical first, mapping lookup
// failures to ErrIdentityLookup and a missing identity to ErrPersonIdentity.
func PersonUIDs(ctx context.Context, people IdentityStore, personID int64) ([]string, error) {
	uids, err := people.ListPersonUIDsContext(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("%w: person %d: %w", ErrIdentityLookup, personID, err)
	}
	if len(uids) == 0 || strings.TrimSpace(uids[0]) == "" {
		return nil, fmt.Errorf("%w: person %d", ErrPersonIdentity, personID)
	}
	return uids, nil
}

// AdditionalPersonKey lets Kata filter a shared task by each additional UID.
func AdditionalPersonKey(uid string) string { return PersonMetadataKey + "." + uid }

func personLinkUID(key string, value any) (string, bool) {
	uid, ok := value.(string)
	return uid, ok && strings.TrimSpace(uid) != "" && (key == PersonMetadataKey || key == AdditionalPersonKey(uid))
}

func personLinks(metadata map[string]any, uids []string) ([]string, error) {
	var links []string
	for key, value := range metadata {
		uid, ok := personLinkUID(key, value)
		if !ok {
			if key == PersonMetadataKey || slices.ContainsFunc(uids, func(u string) bool { return key == AdditionalPersonKey(u) }) {
				return nil, ErrUnsafePersonMetadata
			}
			continue
		}
		if slices.Contains(uids, uid) {
			links = append(links, key)
		}
	}
	return links, nil
}

func (s Service) otherPeople(ctx context.Context, metadata map[string]any, uids []string) ([]string, error) {
	var names []string
	seen := make(map[int64]bool)
	for key, value := range metadata {
		uid, ok := personLinkUID(key, value)
		if !ok || slices.Contains(uids, uid) {
			continue
		}
		person, err := s.People.ResolvePersonByVCardUIDContext(ctx, uid)
		if errors.Is(err, store.ErrPersonNotFound) {
			alias, lookupErr := s.People.ResolveRetiredPersonUIDContext(ctx, uid)
			if errors.Is(lookupErr, store.ErrPersonUIDAliasNotFound) || (lookupErr == nil && alias.SurvivingPersonID == nil) {
				continue
			}
			if lookupErr != nil {
				return nil, fmt.Errorf("%w: %w", ErrIdentityLookup, lookupErr)
			}
			person, err = s.People.GetPersonContext(ctx, *alias.SurvivingPersonID)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrIdentityLookup, err)
		}
		if seen[person.ID] {
			continue
		}
		seen[person.ID] = true
		name := fmt.Sprintf("Person %d", person.ID)
		if person.DisplayName != nil && strings.TrimSpace(*person.DisplayName) != "" {
			name = *person.DisplayName
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// NormalizeList folds whitespace and case; an empty name is the default list.
func NormalizeList(value string) (string, error) {
	value = strings.ToLower(strings.Join(strings.Fields(value), " "))
	if value == "" {
		return DefaultList, nil
	}
	if len(value) > 80 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%w: invalid list name", taskclient.ErrRequestRejected)
	}
	return value, nil
}

func itemFromTask(task taskclient.KataTask) (Item, error) {
	list := DefaultList
	if value, exists := task.Metadata[ListMetadataKey]; exists {
		text, ok := value.(string)
		if !ok {
			return Item{}, ErrUnsafeListMetadata
		}
		var err error
		list, err = NormalizeList(text)
		if err != nil {
			return Item{}, ErrUnsafeListMetadata
		}
	}
	state := StateOpen
	if task.Status == "closed" {
		state = StateCompleted
	}
	return Item{UID: task.UID, Ref: task.Ref, QualifiedRef: task.QualifiedRef, Project: task.Project, Title: task.Title, Body: task.Body, Revision: task.Revision, List: list, Status: task.Status, State: state, PriorityValue: task.PriorityValue, Labels: append([]string{}, task.Labels...), Owner: task.Owner, WebURL: SafeWebURL(task.WebURL)}, nil
}

// SafeWebURL keeps a Kata link only when it is an absolute http(s) URL.
func SafeWebURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	return raw
}
