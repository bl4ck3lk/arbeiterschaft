package policy

import (
	"encoding/json"
	"testing"
)

func str(s string) *string { return &s }

var (
	ext  = ToolInfo{Identity: "files__write", Default: Ask}
	bash = ToolInfo{Identity: "shell", Default: Ask, ArgvField: "argv"}
	safe = ToolInfo{Identity: "note", Default: Allow}
)

func eval(rules []Rule, t ToolInfo, args string) Decision {
	return Evaluate(rules, t, json.RawMessage(args)).Decision
}

func TestDefaultsWhenNoRuleMatches(t *testing.T) {
	if eval(nil, ext, `{}`) != Ask || eval(nil, safe, `{}`) != Allow {
		t.Fatal("tool defaults must apply")
	}
	r := Evaluate([]Rule{{Tool: "other", Decision: Allow}}, ext, nil)
	if r.Decision != Ask || r.Source != "tool_default" || r.Rule != nil {
		t.Fatalf("%+v", r)
	}
}

func TestPrecedenceBlockThenAskThenAllow(t *testing.T) {
	rules := []Rule{{Tool: "files__write", Decision: Allow}, {Tool: "files__write", Decision: Ask}, {Tool: "files__write", Decision: Block}}
	if eval(rules, ext, `{}`) != Block || eval(rules[:2], ext, `{}`) != Ask || eval(rules[:1], ext, `{}`) != Allow {
		t.Fatal("precedence")
	}
}

func TestLiteralAndRegexConditions(t *testing.T) {
	rules := []Rule{
		{Tool: "files__write", Decision: Allow, Args: map[string]ArgCond{"path": {Regex: `/tmp/[a-z]+\.txt`}}},
		{Tool: "files__write", Decision: Block, Args: map[string]ArgCond{"path": {Equals: str("/etc/passwd")}}},
	}
	cases := map[string]Decision{
		`{"path":"/tmp/notes.txt"}`:      Allow,
		`{"path":"/tmp/notes.txt.evil"}`: Ask, // regex must match the whole value
		`{"path":"x/tmp/notes.txt"}`:     Ask,
		`{"path":"/etc/passwd"}`:         Block,
		`{"path":"/etc/passwd2"}`:        Ask,
		`{}`:                             Ask, // a missing argument matches no condition
		`{"path":5}`:                     Ask,
	}
	for args, want := range cases {
		if got := eval(rules, ext, args); got != want {
			t.Errorf("%s: got %s want %s", args, got, want)
		}
	}
	// An alternation must not escape the anchor.
	alt := []Rule{{Tool: "files__write", Decision: Allow, Args: map[string]ArgCond{"path": {Regex: `a|b`}}}}
	if eval(alt, ext, `{"path":"xb"}`) != Ask || eval(alt, ext, `{"path":"b"}`) != Allow {
		t.Fatal("alternation anchoring")
	}
}

func TestArgvPrefixOnlyForToolsThatDeclareIt(t *testing.T) {
	rules := []Rule{{Tool: "shell", Decision: Allow, ArgvPrefix: []string{"git", "status"}}}
	if eval(rules, bash, `{"argv":["git","status","-s"]}`) != Allow {
		t.Fatal("prefix should match")
	}
	for _, a := range []string{`{"argv":["git"]}`, `{"argv":["git","statusx"]}`, `{"argv":["rm","-rf","/"]}`, `{"argv":"git status"}`, `{}`} {
		if eval(rules, bash, a) != Ask {
			t.Errorf("%s must not match", a)
		}
	}
	noArgv := ToolInfo{Identity: "shell", Default: Ask}
	if eval(rules, noArgv, `{"argv":["git","status"]}`) != Ask {
		t.Fatal("a tool without a declared argument vector ignores prefix rules")
	}
}

func TestValidate(t *testing.T) {
	bad := []Rule{
		{Decision: Allow}, {Tool: "x", Decision: "maybe"},
		{Tool: "x", Decision: Allow, Args: map[string]ArgCond{"a": {}}},
		{Tool: "x", Decision: Allow, Args: map[string]ArgCond{"a": {Equals: str("1"), Regex: "1"}}},
		{Tool: "x", Decision: Allow, Args: map[string]ArgCond{"a": {Regex: "("}}},
	}
	for i, r := range bad {
		if r.Validate() == nil {
			t.Errorf("rule %d should be invalid", i)
		}
	}
	if (Rule{Tool: "x", Decision: Ask, Args: map[string]ArgCond{"a": {Regex: "a+"}}}).Validate() != nil {
		t.Error("valid rule rejected")
	}
}
