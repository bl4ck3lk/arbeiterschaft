package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

var skillOffset = map[string]any{
	"type": "integer", "minimum": 0,
	"description": "Byte offset. If the result ends with [next offset: N], repeat the same call with offset N.",
}

func skillPage(text string, args map[string]any) (string, bool, error) {
	start := 0
	if value, provided := args["offset"]; provided {
		n, ok := value.(float64)
		if !ok || n < 0 || n > float64(len(text)) || n != float64(int(n)) {
			return "offset must be a whole number of bytes within the text", true, nil
		}
		start = int(n)
		if start < len(text) && !utf8.RuneStart(text[start]) {
			return "offset must be at the start of a UTF-8 character", true, nil
		}
	}
	if len(text)-start <= maxToolOutput {
		return text[start:], false, nil
	}
	// Reserve room for the continuation marker so callTool never clips it.
	page, _ := cutText(text[start:], maxToolOutput-48)
	return page + fmt.Sprintf("\n[next offset: %d]", start+len(page)), false, nil
}

// loadSkillTool lets an agent load the full L2 instructions (and L3 resource list)
// of one of its assigned skills at the revision pinned when the run started.
func (rt *Runtime) loadSkillTool(bundle defs.Bundle) *tools.Tool {
	names := make([]string, 0, len(bundle.Skills))
	enum := make([]any, 0, len(bundle.Skills))
	byName := make(map[string]defs.Def, len(bundle.Skills))
	for _, s := range bundle.Skills {
		names = append(names, s.Name)
		enum = append(enum, s.Name)
		byName[s.Name] = s
	}
	schema, _ := json.Marshal(map[string]any{
		"type":     "object",
		"required": []string{"name"},
		"properties": map[string]any{
			"name":   map[string]any{"type": "string", "enum": enum},
			"offset": skillOffset,
		},
	})
	return &tools.Tool{
		Identity:    "load_skill",
		Source:      "builtin",
		Available:   true,
		Default:     policy.Allow,
		Trusted:     true,
		RepeatSafe:  true,
		Schema:      schema,
		Description: "Load the full instructions and bundled resource list for an assigned skill. Available skills: " + strings.Join(names, ", "),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			var raw map[string]any
			if json.Unmarshal(args, &raw) != nil {
				return "load_skill needs a skill name", true, nil
			}
			for k := range raw {
				if k != "name" && k != "offset" {
					return fmt.Sprintf("load_skill does not take an argument named %q", k), true, nil
				}
			}
			name, _ := raw["name"].(string)
			name = strings.TrimSpace(name)
			if name == "" {
				return "load_skill needs a skill name", true, nil
			}
			s, ok := byName[name]
			if !ok {
				return fmt.Sprintf("skill %q is not assigned to this agent", name), true, nil
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "# Skill: %s\n\n%s", s.Name, s.Instructions)
			if paths := bundle.SkillResources[s.Name]; len(paths) > 0 {
				sb.WriteString("\n\n## Bundled resources\nCall `load_skill_resource` with `skill` and `path` to read any of these files:")
				for _, p := range paths {
					fmt.Fprintf(&sb, "\n- %s", p)
				}
			}
			return skillPage(sb.String(), raw)
		},
	}
}

// loadSkillResourceTool reads an L3 resource file (under references/, assets/ or scripts/)
// from the pinned revision of one of the agent's assigned skills.
func (rt *Runtime) loadSkillResourceTool(bundle defs.Bundle) *tools.Tool {
	enum := make([]any, 0, len(bundle.Skills))
	for _, s := range bundle.Skills {
		enum = append(enum, s.Name)
	}
	schema, _ := json.Marshal(map[string]any{
		"type":     "object",
		"required": []string{"skill", "path"},
		"properties": map[string]any{
			"skill":  map[string]any{"type": "string", "enum": enum},
			"path":   map[string]any{"type": "string"},
			"offset": skillOffset,
		},
	})
	return &tools.Tool{
		Identity:    "load_skill_resource",
		Source:      "builtin",
		Available:   true,
		Default:     policy.Allow,
		Trusted:     true,
		RepeatSafe:  true,
		Schema:      schema,
		Description: "Read a bundled file (under references/, assets/ or scripts/) from an assigned skill.",
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			var raw map[string]any
			if json.Unmarshal(args, &raw) != nil {
				return "load_skill_resource needs skill and path", true, nil
			}
			for k := range raw {
				if k != "skill" && k != "path" && k != "offset" {
					return fmt.Sprintf("load_skill_resource does not take an argument named %q", k), true, nil
				}
			}
			skillName, _ := raw["skill"].(string)
			resPath, _ := raw["path"].(string)
			skillName = strings.TrimSpace(skillName)
			resPath = strings.TrimSpace(resPath)
			if skillName == "" || resPath == "" {
				return "load_skill_resource needs non-empty skill and path", true, nil
			}
			rev, ok := bundle.SkillRev[skillName]
			if !ok {
				return fmt.Sprintf("skill %q is not assigned to this agent", skillName), true, nil
			}
			content, err := defs.ResourceContent(ctx, rt.DB, rev, resPath)
			if errors.Is(err, defs.ErrNotFound) {
				return fmt.Sprintf("skill %q has no bundled resource at %q", skillName, resPath), true, nil
			}
			if err != nil {
				return "", false, err
			}
			return skillPage(content, raw)
		},
	}
}
