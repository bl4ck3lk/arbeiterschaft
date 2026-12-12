// Package policy decides whether a tool call is allowed, needs approval, or is blocked.
package policy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

type Decision string

const (
	Allow Decision = "allow"
	Ask   Decision = "ask"
	Block Decision = "block"
)

// ArgCond is a condition on one named argument. Exactly one field is set.
// Regex must match the whole value.
type ArgCond struct {
	Equals *string `yaml:"equals" json:"equals,omitempty"`
	Regex  string  `yaml:"regex" json:"regex,omitempty"`
}

// Rule applies to one exact tool identity.
type Rule struct {
	Tool       string             `yaml:"tool" json:"tool"`
	Decision   Decision           `yaml:"decision" json:"decision"`
	Args       map[string]ArgCond `yaml:"args" json:"args,omitempty"`
	ArgvPrefix []string           `yaml:"argv_prefix" json:"argv_prefix,omitempty"`
}

// Validate checks a rule's shape. It does not need the tool registry.
func (r Rule) Validate() error {
	if r.Tool == "" {
		return fmt.Errorf("rule needs a tool")
	}
	switch r.Decision {
	case Allow, Ask, Block:
	default:
		return fmt.Errorf("rule for %q: decision must be allow, ask or block", r.Tool)
	}
	for name, c := range r.Args {
		if (c.Equals == nil) == (c.Regex == "") {
			return fmt.Errorf("rule for %q, argument %q: set exactly one of equals or regex", r.Tool, name)
		}
		if c.Regex != "" {
			if _, err := compile(c.Regex); err != nil {
				return fmt.Errorf("rule for %q, argument %q: bad regex: %v", r.Tool, name, err)
			}
		}
	}
	return nil
}

// compile anchors the expression so it must match the whole value.
func compile(expr string) (*regexp.Regexp, error) { return regexp.Compile(`\A(?:` + expr + `)\z`) }

// ToolInfo is what the policy needs to know about a tool.
type ToolInfo struct {
	Identity  string
	Default   Decision // used when no rule matches
	ArgvField string   // name of the argument that holds a command argument vector, if the tool declares one
}

// Result explains a decision.
type Result struct {
	Decision Decision
	Source   string // rule | tool_default
	Rule     *Rule
}

func argString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw)) // numbers, booleans and so on, as JSON text
}

func (r Rule) matches(t ToolInfo, args map[string]json.RawMessage) bool {
	if r.Tool != t.Identity {
		return false
	}
	for name, c := range r.Args {
		raw, ok := args[name]
		if !ok {
			return false
		}
		v := argString(raw)
		if c.Equals != nil && v != *c.Equals {
			return false
		}
		if c.Regex != "" {
			re, err := compile(c.Regex)
			if err != nil || !re.MatchString(v) {
				return false
			}
		}
	}
	if len(r.ArgvPrefix) > 0 {
		if t.ArgvField == "" {
			return false // only tools that declare an argument vector use prefix matching
		}
		var argv []string
		if json.Unmarshal(args[t.ArgvField], &argv) != nil || len(argv) < len(r.ArgvPrefix) {
			return false
		}
		for i, p := range r.ArgvPrefix {
			if argv[i] != p {
				return false
			}
		}
	}
	return true
}

// Evaluate returns the decision for one call. Block beats ask, and ask beats
// allow. With no matching rule the tool's own default applies.
func Evaluate(rules []Rule, t ToolInfo, rawArgs json.RawMessage) Result {
	args := map[string]json.RawMessage{}
	json.Unmarshal(rawArgs, &args) // non-object arguments match no named condition
	var best *Rule
	rank := map[Decision]int{Allow: 1, Ask: 2, Block: 3}
	for i := range rules {
		if rules[i].matches(t, args) && (best == nil || rank[rules[i].Decision] > rank[best.Decision]) {
			best = &rules[i]
		}
	}
	if best != nil {
		return Result{Decision: best.Decision, Source: "rule", Rule: best}
	}
	d := t.Default
	if d == "" {
		d = Ask
	}
	return Result{Decision: d, Source: "tool_default"}
}
