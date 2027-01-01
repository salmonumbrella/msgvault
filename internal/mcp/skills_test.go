package mcp

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/mcpskills"
	"go.kenn.io/msgvault/docs"
	"go.kenn.io/msgvault/internal/skills"
)

func TestSkillsToolServesEveryBundledGuide(t *testing.T) {
	rendered, err := skills.Render("")
	require.NoError(t, err)
	want := []string{"workflow", "people-review"}
	for _, skill := range rendered {
		want = append(want, skill.Name)
	}

	owner := allMCPToolOptions()
	withoutLookup := owner
	withoutLookup.ContactRoutesBackend = nil
	for name, opts := range map[string]ServeOptions{
		"owner": owner, "without lookup": withoutLookup, "delegated": {DelegatedOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			assertions, requirements := assert.New(t), require.New(t)
			session := task5ConnectClient(t, opts, false)
			instructions := session.InitializeResult().Instructions
			assertions.Contains(instructions, "msgvault_skills {}")
			if name == "without lookup" {
				assertions.NotContains(toolsByName(t, rawListTools(t, opts, false)), ToolFindContactCandidates)
			}
			if opts.DelegatedOnly {
				assertions.NotContains(instructions, "people-review")
			} else {
				assertions.Contains(instructions, "Before catching the user up on a person or reviewing their week, read the people-review guide.")
			}

			listed, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "msgvault_skills", Arguments: map[string]any{}})
			requirements.NoError(err)
			requirements.False(listed.IsError, task5SDKResultText(listed))
			catalog := task5StructuredAs[mcpskills.Output](t, listed)
			list := task5SDKResultText(listed)
			var names []string
			for _, entry := range catalog.Skills {
				names = append(names, entry.Name)
				assertions.NotEmpty(entry.Title, entry.Name)
				assertions.NotEmpty(entry.Summary, entry.Name)
				assertions.Contains(list, "- "+entry.Name+": "+entry.Title+". "+entry.Summary)
			}
			assertions.Equal(want, names)

			for _, name := range want {
				guide, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolSkills, Arguments: map[string]any{"name": name}})
				requirements.NoError(err)
				requirements.False(guide.IsError, task5SDKResultText(guide))
				assertions.Nil(guide.StructuredContent, name)
				text := task5SDKResultText(guide)
				switch name {
				case "workflow":
					assertions.Equal(docs.MCPQuickstart(docs.AgentQuickstart), text)
					continue
				case "people-review":
					assertions.Equal(strings.ReplaceAll(peopleGuide, "\r\n", "\n"), text)
					continue
				}
				assertions.Contains(text, cliSkillNote, name)
				assertions.NotContains(text, "\nname: "+name, "front matter belongs in metadata")
				assertions.NotContains(text, skills.Marker, "install marker does not apply to served guides")
			}

			unknown, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolSkills, Arguments: map[string]any{"name": "missing"}})
			requirements.NoError(err)
			assertions.True(unknown.IsError)
		})
	}
}

func TestPeopleGuideTools(t *testing.T) {
	tools := toolsByName(t, rawListTools(t, allMCPToolOptions(), false))
	// Each name=value example follows the tool it belongs to. Skip narrative
	// field names and response values, as in the quickstart validator.
	var tool string
	for _, match := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(peopleGuide, -1) {
		key, value, argument := strings.Cut(match[1], "=")
		if !argument {
			switch key {
			case "query", "person_id", "ambiguous", "to", "items", "reply_owed", "awaiting_reply",
				"commitments", "owed_by", "owed_to", "today", "truncated", "commitments_truncated", "due_on_or_before",
				"after_id", "next_after_id", "has_more", "cursor", "next_cursor", "offset", "display_name", "address", "+12025550123",
				"effective_date", "overdue", "due_on", "cadence_coverage", "scheduled", "unknown",
				"stale", "coverage_incomplete", "replies", "behind_sources", "identifiers", "id":
				continue
			}
			require.Contains(t, tools, key)
			tool = key
			continue
		}
		encoded, err := json.Marshal(toolInputProperty(t, tools[tool], key))
		require.NoError(t, err)
		var property jsonschema.Schema
		require.NoError(t, json.Unmarshal(encoded, &property))
		schema, err := property.Resolve(nil)
		require.NoError(t, err)
		var example any = value
		if n, err := strconv.Atoi(value); err == nil {
			example = n
		}
		assert.NoError(t, schema.Validate(example), "%s %s", tool, match[1])
	}
}

func TestSkillGuideUsesSkillMetadata(t *testing.T) {
	guide, err := skillGuide(skills.Skill{
		Name: "msgvault-example",
		Content: "---\nname: msgvault-example\ndescription: Find example messages.\n---\n\n" +
			"# Example guide\n\nRun `msgvault search`.\n\n<!-- " + skills.Marker + " v1 -->\n",
	})
	require.NoError(t, err)
	assert.Equal(t, mcpskills.Entry{Name: "msgvault-example", Title: "Example guide", Summary: "Find example messages."}, guide.Entry)
	assert.Equal(t, "# Example guide\n\n"+cliSkillNote+"Run `msgvault search`.\n", guide.Markdown)
}
