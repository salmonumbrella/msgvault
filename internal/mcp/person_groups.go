package mcp

import (
	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func personGroupDefinitions() []operationalDefinition {
	members := closedObject(map[string]*jsonschema.Schema{
		"group_id":   safeIDSchema("Group ID from list_person_groups"),
		"person_ids": {Type: schemaTypeArray, Items: safeIDSchema("person_id from search_people, never its id, or id from list_directory_people"), MinItems: new(1), MaxItems: new(store.MaxPersonBatch), UniqueItems: true},
	}, "group_id", "person_ids")
	return []operationalDefinition{
		newOperationalDefinition("list_person_groups", "List groups in saved order with IDs and member counts.", OperationFamilyRecords, closedObject(nil), outputSchemaFor[generated.PersonGroupsResponse](), false),
		newOperationalDefinition("list_person_categories", "List tags and person counts for the list_directory_people category filter.", OperationFamilyRecords, closedObject(nil), outputSchemaFor[generated.PersonCategoriesResponse](), false),
		newOperationalDefinition("create_person_group", "Create an empty group with approval. On person_group_name_taken, call list_person_groups and use the existing ID.", OperationFamilyRecords, closedObject(map[string]*jsonschema.Schema{"name": stringSchema("Nonblank group name")}, "name"), outputSchemaFor[generated.PersonGroup](), true),
		newOperationalDefinition("add_to_person_group", "Add members with approval. Returns only added IDs. person_profile_not_found means a person ID doesn't exist.", OperationFamilyRecords, members, outputSchemaFor[generated.AddedPersonGroupMembers](), true),
		newOperationalDefinition("remove_from_person_group", "Remove members with approval. Returns only removed IDs.", OperationFamilyRecords, members, outputSchemaFor[generated.RemovedPersonGroupMembers](), true),
	}
}
