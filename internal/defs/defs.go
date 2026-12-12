// Package defs parses agent and skill definitions and imports them.
package defs

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"
)

//go:embed default/main.md
var defaults embed.FS

var NamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)

// Trigger starts a follow-up run of Agent when a run of this agent saves its
// result (On is "run.completed").
type Trigger struct {
	On    string `yaml:"on" json:"on"`
	Agent string `yaml:"agent" json:"agent"`
}

// ID is stable for a trigger's position in the definition revision that fired it.
func (t Trigger) ID(source string, i int) string {
	return fmt.Sprintf("%s#%d:%s>%s", source, i, t.On, t.Agent)
}

// Resource is one UTF-8 text file bundled under references/, assets/, or scripts/ of a skill revision.
type Resource struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Def is a parsed definition.
type Def struct {
	Kind                   string                  `yaml:"-"`
	Name                   string                  `yaml:"-"`
	Description            string                  `yaml:"description"`
	Tools                  []string                `yaml:"tools"`
	Delegates              []string                `yaml:"delegates"`
	Skills                 []string                `yaml:"skills"`
	SkillMode              string                  `yaml:"skill_mode"`
	ModelProfile           string                  `yaml:"model_profile"`
	ResultSchema           map[string]any          `yaml:"result_schema"`
	Rules                  []policy.Rule           `yaml:"rules"`
	Triggers               []Trigger               `yaml:"triggers"`
	Questions              map[string]llm.Question `yaml:"questions"`
	OnMissingDecisionModel string                  `yaml:"on_missing_decision_model"`
	Instructions           string                  `yaml:"-"`
}

// skillFrontMatter accepts portable Agent Skills (SKILL.md) metadata keys on kind == "skill"
// while still using KnownFields(true) to reject unknown keys and letting Validate reject agent-only fields.
type skillFrontMatter struct {
	Def           `yaml:",inline"`
	DeclaredName  string         `yaml:"name"`
	License       string         `yaml:"license"`
	Compatibility string         `yaml:"compatibility"`
	Metadata      map[string]any `yaml:"metadata"`
	AllowedTools  any            `yaml:"allowed-tools"`
}

// Parse reads a Markdown file with YAML front matter.
func Parse(kind, name, body string) (Def, error) {
	d := Def{Kind: kind, Name: name}
	if !NamePattern.MatchString(name) {
		return d, fmt.Errorf("name %q must match %s", name, NamePattern)
	}
	body = strings.ReplaceAll(body, "\r\n", "\n") // a file saved on Windows
	rest := body
	if strings.HasPrefix(body, "---\n") {
		end := strings.Index(body[4:], "\n---")
		if end < 0 {
			return d, errors.New("front matter is not closed with ---")
		}
		dec := yaml.NewDecoder(strings.NewReader(body[4 : 4+end]))
		dec.KnownFields(true)
		if kind == "skill" {
			sf := skillFrontMatter{Def: d}
			if err := dec.Decode(&sf); err != nil && !errors.Is(err, io.EOF) {
				return d, fmt.Errorf("front matter: %w", err)
			}
			d = sf.Def
		} else {
			if err := dec.Decode(&d); err != nil && !errors.Is(err, io.EOF) {
				return d, fmt.Errorf("front matter: %w", err)
			}
		}
		rest = strings.TrimPrefix(body[4+end+4:], "\n")
	}
	d.Kind, d.Name = kind, name
	d.Instructions = strings.TrimSpace(rest)
	if len(d.Questions) > 0 {
		if norm, probs := ValidateQuestions(d.Questions); len(probs) == 0 {
			d.Questions = norm
		}
	}
	if d.Instructions == "" && !(kind == "agent" && len(d.Questions) > 0) {
		return d, errors.New("instructions are empty")
	}
	return d, nil
}

// Current returns the current revision of a definition.
func Current(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, kind, name string) (Def, int64, error) {
	var rev int64
	var body string
	err := q.QueryRow(ctx, `SELECT r.id, r.body FROM definitions d JOIN definition_revisions r ON r.id = d.current_revision
		WHERE d.kind=$1 AND d.name=$2`, kind, name).Scan(&rev, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return Def{}, 0, &missingError{kind, name}
	}
	if err != nil {
		return Def{}, 0, err
	}
	d, err := Parse(kind, name, body)
	return d, rev, err
}

// ErrNotFound matches the error Current returns for a definition that does not exist.
var ErrNotFound = errors.New("definition not found")

type missingError struct{ kind, name string }

func (e *missingError) Error() string        { return fmt.Sprintf("%s %q does not exist", e.kind, e.name) }
func (e *missingError) Is(target error) bool { return target == ErrNotFound }

// ImportIfEmpty loads the Markdown files in dir as first revisions when the
// database holds no definitions. The default main agent is added if absent.
func ImportIfEmpty(ctx context.Context, pool *pgxpool.Pool, dir string) error {
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM definitions`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	files, probs, err := readDirEntries(dir)
	if err != nil {
		return err
	}
	if len(probs) > 0 {
		return &ValidationError{probs}
	}
	if _, ok := files[[2]string{"agent", "main"}]; !ok {
		b, _ := defaults.ReadFile("default/main.md")
		files[[2]string{"agent", "main"}] = dirEntry{Body: string(b)}
	}
	agents, skills := map[string]bool{}, map[string]bool{}
	for k := range files {
		if k[0] == "agent" {
			agents[k[1]] = true
		} else {
			skills[k[1]] = true
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for k, entry := range files {
		// The same checks as a browser save, so a bad permission rule cannot enter at first start.
		if _, err := Validate(k[0], k[1], entry.Body, agents, skills); err != nil {
			return fmt.Errorf("%s %q: %w", k[0], k[1], err)
		}
		if err := InsertWithResources(ctx, tx, k[0], k[1], entry.Body, entry.Resources, "import"); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Insert creates a definition with its first revision.
func Insert(ctx context.Context, tx pgx.Tx, kind, name, body, author string) error {
	return InsertWithResources(ctx, tx, kind, name, body, nil, author)
}

// InsertWithResources creates a definition with its first revision and any bundled skill resources.
func InsertWithResources(ctx context.Context, tx pgx.Tx, kind, name, body string, resources []Resource, author string) error {
	var id, rev int64
	if err := tx.QueryRow(ctx, `INSERT INTO definitions (kind, name) VALUES ($1,$2) RETURNING id`, kind, name).Scan(&id); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO definition_revisions (definition_id, body, author) VALUES ($1,$2,$3) RETURNING id`,
		id, body, author).Scan(&rev); err != nil {
		return err
	}
	if kind == "skill" && len(resources) > 0 {
		for _, r := range resources {
			if _, err := tx.Exec(ctx, `INSERT INTO skill_resources (revision_id, path, content) VALUES ($1,$2,$3)`, rev, r.Path, r.Content); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec(ctx, `UPDATE definitions SET current_revision=$1 WHERE id=$2`, rev, id)
	return err
}
