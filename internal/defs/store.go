package defs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Querier is the read side shared by pools and transactions.
type Querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// ConflictError means the definition moved since the editor opened it.
type ConflictError struct {
	Latest     int64
	LatestBody string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("the definition changed (now at revision %d); nothing was saved", e.Latest)
}

// ValidationError lists every problem found in a definition.
type ValidationError struct{ Problems []string }

func (e *ValidationError) Error() string { return strings.Join(e.Problems, "; ") }

// afterRevisionInsert lets tests stop the process between the two writes of a save.
var afterRevisionInsert func() error

// names returns the existing definition names of a kind, plus extra.
func names(ctx context.Context, q Querier, kind string, extra map[string]bool) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := q.Query(ctx, `SELECT name FROM definitions WHERE kind=$1`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	for n := range extra {
		out[n] = true
	}
	return out, rows.Err()
}

var questionKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidateQuestions checks and normalizes a System One question map.
func ValidateQuestions(qs map[string]llm.Question) (map[string]llm.Question, []string) {
	if len(qs) == 0 {
		return nil, []string{"at least one question is required"}
	}
	if len(qs) > 64 {
		return nil, []string{"at most 64 questions are allowed"}
	}
	keys := make([]string, 0, len(qs))
	for k := range qs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	norm := make(map[string]llm.Question, len(qs))
	var p []string
	for _, k := range keys {
		q := qs[k]
		if !questionKeyRe.MatchString(k) {
			p = append(p, fmt.Sprintf("question %q: name must be 1-64 letters, digits, dashes or underscores", k))
		}
		inst := strings.TrimSpace(q.Instructions)
		if inst == "" {
			p = append(p, fmt.Sprintf("question %q: instructions are required", k))
		} else if len(inst) > 4000 {
			p = append(p, fmt.Sprintf("question %q: instructions are too long", k))
		}
		q.Instructions = inst
		switch q.Type {
		case "choice":
			switch c := q.Criteria.(type) {
			case map[string]string:
				if len(c) < 2 || len(c) > 255 {
					p = append(p, fmt.Sprintf("question %q: choice criteria must have 2 to 255 options", k))
				} else {
					m := make(map[string]string, len(c))
					for opt, desc := range c {
						if strings.TrimSpace(opt) == "" || len(opt) > 128 {
							p = append(p, fmt.Sprintf("question %q: choice option name %q must be 1-128 characters", k, opt))
						}
						if len(desc) > 1000 {
							p = append(p, fmt.Sprintf("question %q: choice option %q description is too long", k, opt))
						}
						m[opt] = desc
					}
					q.Criteria = m
				}
			case map[string]any:
				if len(c) < 2 || len(c) > 255 {
					p = append(p, fmt.Sprintf("question %q: choice criteria must have 2 to 255 options", k))
				} else {
					m := make(map[string]string, len(c))
					optKeys := make([]string, 0, len(c))
					for opt := range c {
						optKeys = append(optKeys, opt)
					}
					sort.Strings(optKeys)
					for _, opt := range optKeys {
						if strings.TrimSpace(opt) == "" || len(opt) > 128 {
							p = append(p, fmt.Sprintf("question %q: choice option name %q must be 1-128 characters", k, opt))
						}
						desc, ok := c[opt].(string)
						if !ok {
							p = append(p, fmt.Sprintf("question %q: choice option %q description must be a string", k, opt))
							continue
						}
						if len(desc) > 1000 {
							p = append(p, fmt.Sprintf("question %q: choice option %q description is too long", k, opt))
						}
						m[opt] = desc
					}
					q.Criteria = m
				}
			default:
				p = append(p, fmt.Sprintf("question %q: choice questions require a map of 2 to 255 options under criteria", k))
			}
		case "score":
			switch c := q.Criteria.(type) {
			case []string:
				if len(c) < 2 || len(c) > 10 {
					p = append(p, fmt.Sprintf("question %q: score criteria must have 2 to 10 ordered levels", k))
				} else {
					levels := make([]string, len(c))
					for i, lv := range c {
						if strings.TrimSpace(lv) == "" || len(lv) > 500 {
							p = append(p, fmt.Sprintf("question %q: score level %d must be 1-500 characters", k, i+1))
						}
						levels[i] = lv
					}
					q.Criteria = levels
				}
			case []any:
				if len(c) < 2 || len(c) > 10 {
					p = append(p, fmt.Sprintf("question %q: score criteria must have 2 to 10 ordered levels", k))
				} else {
					levels := make([]string, len(c))
					for i, raw := range c {
						lv, ok := raw.(string)
						if !ok || strings.TrimSpace(lv) == "" || len(lv) > 500 {
							p = append(p, fmt.Sprintf("question %q: score level %d must be a non-empty string (up to 500 characters)", k, i+1))
							continue
						}
						levels[i] = lv
					}
					q.Criteria = levels
				}
			default:
				p = append(p, fmt.Sprintf("question %q: score questions require a list of 2 to 10 levels under criteria", k))
			}
		case "noul":
			if q.Criteria != nil {
				p = append(p, fmt.Sprintf("question %q: noul questions do not take criteria", k))
			}
		default:
			p = append(p, fmt.Sprintf("question %q: type must be choice, score or noul", k))
		}
		norm[k] = q
	}
	return norm, p
}

const (
	maxSkillResources = 64
	maxResourceBytes  = 256 << 10
)

// ValidateResources validates and sorts L3 skill resource files.
func ValidateResources(rs []Resource) ([]Resource, []string) {
	if len(rs) == 0 {
		return nil, nil
	}
	var p []string
	if len(rs) > maxSkillResources {
		p = append(p, fmt.Sprintf("a skill may bundle at most %d resource files", maxSkillResources))
		return nil, p
	}
	seen := map[string]bool{}
	norm := make([]Resource, 0, len(rs))
	for _, r := range rs {
		rp := strings.TrimSpace(r.Path)
		switch {
		case rp == "":
			p = append(p, "resource path cannot be empty")
			continue
		case len(rp) > 200 || !utf8.ValidString(rp) || strings.ContainsRune(rp, 0):
			p = append(p, fmt.Sprintf("resource %q: invalid path", rp))
			continue
		case strings.Contains(rp, "\\") || strings.HasPrefix(rp, "/") || strings.HasSuffix(rp, "/") || path.Clean(rp) != rp:
			p = append(p, fmt.Sprintf("resource %q: path must be a clean relative path using /", rp))
			continue
		}
		allowed := strings.HasPrefix(rp, "references/") || strings.HasPrefix(rp, "assets/") || strings.HasPrefix(rp, "scripts/")
		if !allowed || strings.HasSuffix(rp, "/") || strings.Count(rp, "/") < 1 || rp[strings.IndexByte(rp, '/')+1:] == "" {
			p = append(p, fmt.Sprintf("resource %q: path must be under references/, assets/ or scripts/", rp))
			continue
		}
		if seen[rp] {
			p = append(p, fmt.Sprintf("resource %q is listed twice", rp))
			continue
		}
		seen[rp] = true
		if !utf8.ValidString(r.Content) || strings.ContainsRune(r.Content, 0) {
			p = append(p, fmt.Sprintf("resource %q: content must be valid UTF-8 text without NUL bytes", rp))
			continue
		}
		if len(r.Content) > maxResourceBytes {
			p = append(p, fmt.Sprintf("resource %q: exceeds %d bytes", rp, maxResourceBytes))
			continue
		}
		norm = append(norm, Resource{Path: rp, Content: strings.ReplaceAll(r.Content, "\r\n", "\n")})
	}
	sort.Slice(norm, func(i, j int) bool { return norm[i].Path < norm[j].Path })
	return norm, p
}

// Validate parses body and checks references. agents and skills hold the
// names that exist (including definitions that are about to be added).
// Imports and browser saves both use this function.
func Validate(kind, name, body string, agents, skills map[string]bool) (Def, error) {
	d, err := Parse(kind, name, body)
	if err != nil {
		return d, &ValidationError{[]string{err.Error()}}
	}
	var p []string
	if kind == "skill" {
		if len(d.Tools)+len(d.Delegates)+len(d.Skills)+len(d.Rules)+len(d.Triggers)+len(d.Questions) > 0 || d.ModelProfile != "" || d.ResultSchema != nil || d.OnMissingDecisionModel != "" || d.SkillMode != "" {
			p = append(p, "a skill may only have a description and instructions; it works inside each agent's permissions")
		}
	} else {
		if d.SkillMode != "" && d.SkillMode != "progressive" && d.SkillMode != "eager" {
			p = append(p, "skill_mode must be progressive or eager")
		}
		if d.OnMissingDecisionModel != "" {
			if len(d.Questions) == 0 {
				p = append(p, "on_missing_decision_model is only valid on decision agents (with questions)")
			} else if d.OnMissingDecisionModel != "fail" && d.OnMissingDecisionModel != "skip" {
				p = append(p, "on_missing_decision_model must be fail or skip")
			}
		}
		if len(d.Questions) > 0 {
			norm, qp := ValidateQuestions(d.Questions)
			p = append(p, qp...)
			d.Questions = norm
			if len(d.Tools)+len(d.Delegates)+len(d.Skills)+len(d.Rules) > 0 {
				p = append(p, "a decision agent (with questions) is single-pass and cannot list tools, delegates, skills or rules")
			}
			if d.SkillMode != "" {
				p = append(p, "a decision agent (with questions) is single-pass and cannot set skill_mode")
			}
		}
		for _, x := range d.Delegates {
			if x == name {
				p = append(p, "an agent cannot delegate to itself")
			} else if !agents[x] {
				p = append(p, fmt.Sprintf("delegate %q is not an agent", x))
			}
		}
		for _, t := range d.Triggers {
			if t.On != "run.completed" {
				p = append(p, fmt.Sprintf("trigger on %q: only run.completed is supported", t.On))
			}
			if !agents[t.Agent] {
				p = append(p, fmt.Sprintf("trigger agent %q is not an agent", t.Agent))
			}
		}
		for _, x := range d.Skills {
			if !skills[x] {
				p = append(p, fmt.Sprintf("skill %q does not exist", x))
			}
		}
		for _, x := range d.Tools {
			if strings.TrimSpace(x) == "" {
				p = append(p, "tool names cannot be empty")
			}
			if x == "delegate" {
				p = append(p, `the tool name "delegate" is reserved; list agents under delegates: to allow delegation`)
			}
			if x == "load_skill" || x == "load_skill_resource" {
				p = append(p, fmt.Sprintf("the tool name %q is reserved; list skills under skills: instead", x))
			}
		}
		if d.ResultSchema != nil {
			if t, _ := d.ResultSchema["type"].(string); t == "" {
				p = append(p, `result_schema needs a "type"`)
			}
		}
		assigned := map[string]bool{}
		for _, x := range d.Tools {
			assigned[x] = true
		}
		assigned["ask_owner"] = true // offered to every agent: a rule may ask for approval or block some calls
		if len(d.Delegates) > 0 {
			assigned["delegate"] = true // the built-in delegation tool: a rule may ask for approval or block some calls
		}
		if len(d.Skills) > 0 {
			assigned["load_skill"] = true
			assigned["load_skill_resource"] = true
		}
		for _, r := range d.Rules {
			if err := r.Validate(); err != nil {
				p = append(p, err.Error())
			} else if !assigned[r.Tool] {
				p = append(p, fmt.Sprintf("rule for %q: the agent does not list that tool", r.Tool))
			}
		}
		p = append(p, dupes("tools", d.Tools)...)
		p = append(p, dupes("delegates", d.Delegates)...)
		p = append(p, dupes("skills", d.Skills)...)
	}
	if len(p) > 0 {
		return d, &ValidationError{p}
	}
	return d, nil
}

func dupes(what string, xs []string) (p []string) {
	seen := map[string]bool{}
	for _, x := range xs {
		if seen[x] {
			p = append(p, fmt.Sprintf("%s lists %q twice", what, x))
		}
		seen[x] = true
	}
	return
}

func validateAgainstDB(ctx context.Context, q Querier, kind, name, body string) error {
	a, err := names(ctx, q, "agent", nil)
	if err != nil {
		return err
	}
	s, err := names(ctx, q, "skill", nil)
	if err != nil {
		return err
	}
	_, err = Validate(kind, name, body, a, s)
	return err
}

// Resources returns all bundled L3 resources for a skill revision, sorted by path.
func Resources(ctx context.Context, q Querier, rev int64) ([]Resource, error) {
	rows, err := q.Query(ctx, `SELECT path, content FROM skill_resources WHERE revision_id=$1 ORDER BY path`, rev)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Resource{}
	for rows.Next() {
		var r Resource
		if err := rows.Scan(&r.Path, &r.Content); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ResourceContent returns one bundled L3 resource from a specific skill revision.
func ResourceContent(ctx context.Context, q Querier, rev int64, resPath string) (string, error) {
	var content string
	err := q.QueryRow(ctx, `SELECT content FROM skill_resources WHERE revision_id=$1 AND path=$2`, rev, resPath).Scan(&content)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return content, err
}

// Save publishes a new revision, but only if the definition's current
// revision is still base. Otherwise it saves nothing and returns *ConflictError.
// For skills, existing bundled resources are carried forward unchanged.
func Save(ctx context.Context, pool *pgxpool.Pool, kind, name, body, author string, base int64) (int64, error) {
	return SaveWithResources(ctx, pool, kind, name, body, nil, false, author, base)
}

// SaveWithResources publishes a new revision with optional replacement L3 skill resources.
// When replaceResources is false, existing skill resources from the previous revision are preserved.
func SaveWithResources(ctx context.Context, pool *pgxpool.Pool, kind, name, body string, resources []Resource, replaceResources bool, author string, base int64) (int64, error) {
	if err := validateAgainstDB(ctx, pool, kind, name, body); err != nil {
		return 0, err
	}
	var norm []Resource
	if replaceResources {
		if kind != "skill" && len(resources) > 0 {
			return 0, &ValidationError{[]string{"only skills may bundle resources"}}
		}
		if len(resources) > 0 {
			var probs []string
			norm, probs = ValidateResources(resources)
			if len(probs) > 0 {
				return 0, &ValidationError{probs}
			}
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rev, err := publishWithResources(ctx, tx, kind, name, body, norm, replaceResources, author, &base)
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit(ctx)
}

// publishWithResources locks the definition row, checks base (when given), inserts the
// revision (and its skill_resources) and moves the pointer.
func publishWithResources(ctx context.Context, tx pgx.Tx, kind, name, body string, resources []Resource, replaceResources bool, author string, base *int64) (int64, error) {
	var defID, cur int64
	err := tx.QueryRow(ctx, `SELECT id, current_revision FROM definitions WHERE kind=$1 AND name=$2 FOR UPDATE`, kind, name).Scan(&defID, &cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%s %q does not exist", kind, name)
	}
	if err != nil {
		return 0, err
	}
	if base != nil && cur != *base {
		var latest string
		if err := tx.QueryRow(ctx, `SELECT body FROM definition_revisions WHERE id=$1`, cur).Scan(&latest); err != nil {
			return 0, err
		}
		return 0, &ConflictError{Latest: cur, LatestBody: latest}
	}
	var rev int64
	if err := tx.QueryRow(ctx, `INSERT INTO definition_revisions (definition_id, body, author) VALUES ($1,$2,$3) RETURNING id`,
		defID, body, author).Scan(&rev); err != nil {
		return 0, err
	}
	if kind == "skill" {
		if replaceResources {
			for _, r := range resources {
				if _, err := tx.Exec(ctx, `INSERT INTO skill_resources (revision_id, path, content) VALUES ($1,$2,$3)`, rev, r.Path, r.Content); err != nil {
					return 0, err
				}
			}
		} else {
			if _, err := tx.Exec(ctx, `INSERT INTO skill_resources (revision_id, path, content) SELECT $1, path, content FROM skill_resources WHERE revision_id=$2`, rev, cur); err != nil {
				return 0, err
			}
		}
	}
	if afterRevisionInsert != nil {
		if err := afterRevisionInsert(); err != nil {
			return 0, err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE definitions SET current_revision=$1 WHERE id=$2`, rev, defID)
	return rev, err
}

// Create adds a new definition with its first revision.
func Create(ctx context.Context, pool *pgxpool.Pool, kind, name, body, author string) (int64, error) {
	return CreateWithResources(ctx, pool, kind, name, body, nil, author)
}

// CreateWithResources adds a new definition with its first revision and any bundled skill resources.
func CreateWithResources(ctx context.Context, pool *pgxpool.Pool, kind, name, body string, resources []Resource, author string) (int64, error) {
	if err := validateAgainstDB(ctx, pool, kind, name, body); err != nil {
		return 0, err
	}
	var norm []Resource
	if len(resources) > 0 {
		if kind != "skill" {
			return 0, &ValidationError{[]string{"only skills may bundle resources"}}
		}
		var probs []string
		norm, probs = ValidateResources(resources)
		if len(probs) > 0 {
			return 0, &ValidationError{probs}
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := InsertWithResources(ctx, tx, kind, name, body, norm, author); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return 0, &ValidationError{[]string{fmt.Sprintf("%s %q already exists", kind, name)}}
		}
		return 0, err
	}
	var rev int64
	if err := tx.QueryRow(ctx, `SELECT current_revision FROM definitions WHERE kind=$1 AND name=$2`, kind, name).Scan(&rev); err != nil {
		return 0, err
	}
	return rev, tx.Commit(ctx)
}

// Summary is a list row.
type Summary struct {
	Kind          string    `json:"kind"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	IsDecision    bool      `json:"is_decision,omitempty"`
	ResourceCount int       `json:"resource_count,omitempty"`
	Revision      int64     `json:"revision"`
	UpdatedAt     time.Time `json:"updated_at"`
	Author        string    `json:"author"`
}

func List(ctx context.Context, q Querier) ([]Summary, error) {
	rows, err := q.Query(ctx, `SELECT d.kind, d.name, r.id, r.body, r.created_at, r.author,
		(SELECT count(*) FROM skill_resources sr WHERE sr.revision_id = r.id)
		FROM definitions d JOIN definition_revisions r ON r.id=d.current_revision ORDER BY d.kind, d.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Summary{}
	for rows.Next() {
		var s Summary
		var body string
		if err := rows.Scan(&s.Kind, &s.Name, &s.Revision, &body, &s.UpdatedAt, &s.Author, &s.ResourceCount); err != nil {
			return nil, err
		}
		if d, err := Parse(s.Kind, s.Name, body); err == nil {
			s.Description = d.Description
			s.IsDecision = len(d.Questions) > 0
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RevisionInfo is one history row.
type RevisionInfo struct {
	ID     int64     `json:"id"`
	Author string    `json:"author"`
	At     time.Time `json:"at"`
}

func History(ctx context.Context, q Querier, kind, name string) ([]RevisionInfo, error) {
	rows, err := q.Query(ctx, `SELECT r.id, r.author, r.created_at FROM definition_revisions r
		JOIN definitions d ON d.id=r.definition_id WHERE d.kind=$1 AND d.name=$2 ORDER BY r.id DESC`, kind, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RevisionInfo{}
	for rows.Next() {
		var r RevisionInfo
		if err := rows.Scan(&r.ID, &r.Author, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Body returns one revision's text, scoped to its definition.
func Body(ctx context.Context, q Querier, kind, name string, rev int64) (string, error) {
	var b string
	err := q.QueryRow(ctx, `SELECT r.body FROM definition_revisions r JOIN definitions d ON d.id=r.definition_id
		WHERE d.kind=$1 AND d.name=$2 AND r.id=$3`, kind, name, rev).Scan(&b)
	return b, err
}

// CurrentBody returns the current revision ID and text.
func CurrentBody(ctx context.Context, q Querier, kind, name string) (int64, string, error) {
	var rev int64
	var b string
	err := q.QueryRow(ctx, `SELECT r.id, r.body FROM definitions d JOIN definition_revisions r ON r.id=d.current_revision
		WHERE d.kind=$1 AND d.name=$2`, kind, name).Scan(&rev, &b)
	return rev, b, err
}

// ---- import and export ----

type dirEntry struct {
	Body      string
	Resources []Resource
}

var resourceDirs = []string{"references", "assets", "scripts"}

func readDirEntries(dir string) (map[[2]string]dirEntry, []string, error) {
	files := map[[2]string]dirEntry{}
	var probs []string
	for _, kind := range []string{"agent", "skill"} {
		ms, _ := filepath.Glob(filepath.Join(dir, kind+"s", "*.md"))
		for _, f := range ms {
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, nil, err
			}
			files[[2]string{kind, strings.TrimSuffix(filepath.Base(f), ".md")}] = dirEntry{Body: string(b)}
		}
	}
	// Also support ADK / Agent Skills directories: skills/<name>/SKILL.md + references/, assets/, scripts/.
	skillsDir := filepath.Join(dir, "skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		skillRoot := filepath.Join(skillsDir, name)
		skillMD := filepath.Join(skillRoot, "SKILL.md")
		b, err := os.ReadFile(skillMD)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		k := [2]string{"skill", name}
		if _, dup := files[k]; dup {
			probs = append(probs, fmt.Sprintf("skill %q exists as both skills/%s.md and skills/%s/SKILL.md", name, name, name))
			continue
		}
		var res []Resource
		for _, sub := range resourceDirs {
			subRoot := filepath.Join(skillRoot, sub)
			if _, statErr := os.Stat(subRoot); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			walkErr := filepath.WalkDir(subRoot, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				if d.Name() == ".DS_Store" {
					return nil
				}
				if d.Type()&os.ModeSymlink != 0 {
					rel, _ := filepath.Rel(skillRoot, p)
					probs = append(probs, fmt.Sprintf("skill/%s: symlink %q is not allowed", name, filepath.ToSlash(rel)))
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if d.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(skillRoot, p)
				if err != nil {
					return err
				}
				rel = filepath.ToSlash(rel)
				info, err := d.Info()
				if err != nil {
					return err
				}
				if info.Size() > maxResourceBytes {
					probs = append(probs, fmt.Sprintf("skill/%s: resource %q exceeds %d bytes", name, rel, maxResourceBytes))
					return nil
				}
				rb, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				res = append(res, Resource{Path: rel, Content: string(rb)})
				return nil
			})
			if walkErr != nil {
				return nil, nil, walkErr
			}
		}
		norm, rp := ValidateResources(res)
		for _, msg := range rp {
			probs = append(probs, fmt.Sprintf("skill/%s: %s", name, msg))
		}
		files[k] = dirEntry{Body: string(b), Resources: norm}
	}
	sort.Strings(probs)
	return files, probs, nil
}

func sameResources(a, b []Resource) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].Content != b[i].Content {
			return false
		}
	}
	return true
}

// ImportReport says what an import did.
type ImportReport struct {
	Created, Updated, Unchanged []string
}

// ImportDir validates every Markdown file in dir as one set, then publishes a
// new revision for each file that differs from its current revision. It never
// removes browser revisions: they stay in history.
func ImportDir(ctx context.Context, pool *pgxpool.Pool, dir string) (ImportReport, error) {
	var rep ImportReport
	files, problems, err := readDirEntries(dir)
	if err != nil {
		return rep, err
	}
	agents, err := names(ctx, pool, "agent", nil)
	if err != nil {
		return rep, err
	}
	skills, err := names(ctx, pool, "skill", nil)
	if err != nil {
		return rep, err
	}
	for k := range files {
		if k[0] == "agent" {
			agents[k[1]] = true
		} else {
			skills[k[1]] = true
		}
	}
	for k, entry := range files {
		if _, err := Validate(k[0], k[1], entry.Body, agents, skills); err != nil {
			problems = append(problems, fmt.Sprintf("%s/%s: %v", k[0], k[1], err))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return rep, &ValidationError{problems} // nothing is published
	}
	keys := make([][2]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
	// One transaction publishes the whole set. A run sees the old definitions or all of the new
	// ones, never an agent that points at a skill that is not there yet. On any error the report
	// is empty, because nothing was published.
	tx, err := pool.Begin(ctx)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback(ctx)
	for _, k := range keys {
		label := k[0] + "/" + k[1]
		entry := files[k]
		// Lock the row alone first. A locking join would re-check the join against
		// the old snapshot after waiting for a concurrent save and misread "no rows".
		var cur string
		var defID, curRev int64
		err = tx.QueryRow(ctx, `SELECT id FROM definitions WHERE kind=$1 AND name=$2 FOR UPDATE`, k[0], k[1]).Scan(&defID)
		if err == nil {
			err = tx.QueryRow(ctx, `SELECT r.id, r.body FROM definitions d JOIN definition_revisions r ON r.id=d.current_revision
				WHERE d.id=$1`, defID).Scan(&curRev, &cur)
		}
		var curRes []Resource
		if err == nil && k[0] == "skill" {
			curRes, err = Resources(ctx, tx, curRev)
		}
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if err := InsertWithResources(ctx, tx, k[0], k[1], entry.Body, entry.Resources, "import"); err != nil {
				return ImportReport{}, err
			}
			rep.Created = append(rep.Created, label)
		case err != nil:
			return ImportReport{}, err
		case strings.TrimSpace(cur) == strings.TrimSpace(entry.Body) && sameResources(curRes, entry.Resources):
			rep.Unchanged = append(rep.Unchanged, label)
		default:
			if _, err := publishWithResources(ctx, tx, k[0], k[1], entry.Body, entry.Resources, true, "import", nil); err != nil {
				return ImportReport{}, err
			}
			rep.Updated = append(rep.Updated, label)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return ImportReport{}, err
	}
	return rep, nil
}

// ExportDir writes the current revision of every definition as Markdown.
// Skills with bundled resources are written as ADK directories (skills/<name>/SKILL.md + subdirectories).
func ExportDir(ctx context.Context, q Querier, dir string) (int, error) {
	// One repeatable-read snapshot, so an import that commits meanwhile cannot split a set of related definitions.
	if p, ok := q.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	}); ok {
		tx, err := p.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return 0, err
		}
		defer tx.Rollback(ctx)
		q = tx
	}
	list, err := List(ctx, q)
	if err != nil {
		return 0, err
	}
	for _, s := range list {
		rev, body, err := CurrentBody(ctx, q, s.Kind, s.Name)
		if err != nil {
			return 0, err
		}
		p := filepath.Join(dir, s.Kind+"s")
		if err := os.MkdirAll(p, 0o755); err != nil {
			return 0, err
		}
		markdown := []byte(strings.TrimRight(body, "\n") + "\n")
		if s.Kind == "skill" {
			res, err := Resources(ctx, q, rev)
			if err != nil {
				return 0, err
			}
			if err := exportSkill(p, s.Name, markdown, res); err != nil {
				return 0, err
			}
		} else if err := os.WriteFile(filepath.Join(p, s.Name+".md"), markdown, 0o644); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

// Stage all new files before replacing the resource directories read by
// readDirEntries. Leave other files in the skill directory alone.
func exportSkill(parent, name string, markdown []byte, resources []Resource) error {
	dir := filepath.Join(parent, name)
	flat := dir + ".md"
	for _, p := range []string{parent, dir} {
		info, err := os.Lstat(p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && !info.IsDir() {
			return fmt.Errorf("expected a directory at %s", p)
		}
	}
	entry := filepath.Join(dir, "SKILL.md")
	info, err := os.Lstat(entry)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	bundled := err == nil
	if bundled && !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file at %s", entry)
	}
	if len(resources) > 0 && !bundled {
		for _, sub := range resourceDirs {
			dest := filepath.Join(dir, sub)
			if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("cannot replace %s without an existing SKILL.md", dest)
			}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	stage, err := os.MkdirTemp(parent, ".export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	body := filepath.Join(stage, "body")
	if err := os.WriteFile(body, markdown, 0o644); err != nil {
		return err
	}
	if len(resources) == 0 {
		if err := os.Rename(body, flat); err != nil || !bundled {
			return err
		}
	}
	for _, r := range resources {
		target := filepath.Join(stage, filepath.FromSlash(r.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(r.Content), 0o644); err != nil {
			return err
		}
	}
	for _, sub := range resourceDirs {
		dest := filepath.Join(dir, sub)
		if bundled {
			if err := os.RemoveAll(dest); err != nil {
				return err
			}
		}
		if len(resources) > 0 {
			if err := os.Rename(filepath.Join(stage, sub), dest); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if len(resources) == 0 {
		return os.Remove(entry)
	}
	if err := os.Rename(body, entry); err != nil {
		return err
	}
	if err := os.Remove(flat); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ---- resolution for a run ----

// Bundle is an agent with the skills it uses, at the revisions current when
// the run started.
type Bundle struct {
	Agent          Def
	AgentRev       int64
	Skills         []Def
	SkillRev       map[string]int64
	SkillResources map[string][]string
}

func skillResourcePaths(ctx context.Context, q Querier, rev int64) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT path FROM skill_resources WHERE revision_id=$1 ORDER BY path`, rev)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Resolve reads an agent and its skills in one consistent snapshot.
func Resolve(ctx context.Context, pool *pgxpool.Pool, agent string) (Bundle, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Bundle{}, err
	}
	defer tx.Rollback(ctx)
	b := Bundle{SkillRev: map[string]int64{}, SkillResources: map[string][]string{}}
	if b.Agent, b.AgentRev, err = Current(ctx, tx, "agent", agent); err != nil {
		return b, err
	}
	for _, s := range b.Agent.Skills {
		d, rev, err := Current(ctx, tx, "skill", s)
		if errors.Is(err, ErrNotFound) {
			continue // a skill is advisory prompt context: a missing one must not stop the agent
		}
		if err != nil {
			return b, err
		}
		paths, err := skillResourcePaths(ctx, tx, rev)
		if err != nil {
			return b, err
		}
		b.Skills = append(b.Skills, d)
		b.SkillRev[s] = rev
		if len(paths) > 0 {
			b.SkillResources[s] = paths
		}
	}
	return b, nil
}

// ResolvePinned rebuilds the bundle a run started with, from the revisions saved in its snapshot.
// A run that resumes after a restart or a limit raise keeps the instructions it began with, even if
// the owner edited the definitions meanwhile.
func ResolvePinned(ctx context.Context, q Querier, agent string, agentRev int64, skillRevs map[string]int64) (Bundle, error) {
	b := Bundle{AgentRev: agentRev, SkillRev: map[string]int64{}, SkillResources: map[string][]string{}}
	load := func(kind, name string, rev int64) (Def, error) {
		var body string
		err := q.QueryRow(ctx, `SELECT r.body FROM definition_revisions r JOIN definitions d ON d.id=r.definition_id
			WHERE r.id=$1 AND d.kind=$2 AND d.name=$3`, rev, kind, name).Scan(&body)
		if err != nil {
			return Def{}, fmt.Errorf("revision %d of %s %q: %w", rev, kind, name, err)
		}
		return Parse(kind, name, body)
	}
	var err error
	if b.Agent, err = load("agent", agent, agentRev); err != nil {
		return b, err
	}
	// Only the prompt text is pinned. Permissions always come from the current definition, so an owner
	// who tightens tools, delegates or rules also limits runs that resume.
	cur, _, err := Current(ctx, q, "agent", agent)
	if err != nil {
		return b, err
	}
	b.Agent.Tools, b.Agent.Delegates, b.Agent.Rules = cur.Tools, cur.Delegates, cur.Rules
	b.Agent.Triggers, b.Agent.ResultSchema, b.Agent.ModelProfile = cur.Triggers, cur.ResultSchema, cur.ModelProfile
	b.Agent.OnMissingDecisionModel, b.Agent.SkillMode = cur.OnMissingDecisionModel, cur.SkillMode
	for _, s := range b.Agent.Skills {
		rev, ok := skillRevs[s]
		if !ok {
			continue // the skill did not exist when the run started
		}
		d, err := load("skill", s, rev)
		if err != nil {
			return b, err
		}
		paths, err := skillResourcePaths(ctx, q, rev)
		if err != nil {
			return b, err
		}
		b.Skills = append(b.Skills, d)
		b.SkillRev[s] = rev
		if len(paths) > 0 {
			b.SkillResources[s] = paths
		}
	}
	return b, nil
}

// IsEagerSkills reports whether assigned skills are injected directly into the system prompt.
func (b Bundle) IsEagerSkills() bool {
	return b.Agent.SkillMode == "eager"
}

// HasSkillResources reports whether any assigned skill in the bundle has bundled L3 files.
func (b Bundle) HasSkillResources() bool {
	for _, paths := range b.SkillResources {
		if len(paths) > 0 {
			return true
		}
	}
	return false
}

// System is the system prompt: agent instructions, followed by either L1 skill metadata
// (default progressive mode) or full skill instructions (when skill_mode: eager).
func (b Bundle) System() string {
	var sb strings.Builder
	sb.WriteString(b.Agent.Instructions)
	if len(b.Skills) == 0 {
		return sb.String()
	}
	if b.IsEagerSkills() {
		for _, s := range b.Skills {
			fmt.Fprintf(&sb, "\n\n## Skill: %s\n\n%s", s.Name, s.Instructions)
			if paths := b.SkillResources[s.Name]; len(paths) > 0 {
				fmt.Fprintf(&sb, "\n\nBundled resources for %s (read with load_skill_resource): %s", s.Name, strings.Join(paths, ", "))
			}
		}
		return sb.String()
	}
	sb.WriteString("\n\n## Available skills\n\nBefore starting work that matches one of these skills, call `load_skill` with its name to load its full instructions.")
	if b.HasSkillResources() {
		sb.WriteString(" Use `load_skill_resource` to read any bundled reference, asset or script file mentioned by a skill.")
	}
	for _, s := range b.Skills {
		desc := strings.TrimSpace(s.Description)
		if desc == "" {
			desc = "(no description)"
		}
		if n := len(b.SkillResources[s.Name]); n > 0 {
			fmt.Fprintf(&sb, "\n- `%s`: %s (%d bundled resources)", s.Name, desc, n)
		} else {
			fmt.Fprintf(&sb, "\n- `%s`: %s", s.Name, desc)
		}
	}
	return sb.String()
}

// Snapshot is stored with the run so it can be explained later.
func (b Bundle) Snapshot(profile string, model string) []byte {
	m := map[string]any{
		"agent": b.Agent.Name, "agent_revision": b.AgentRev, "skill_revisions": b.SkillRev,
		"tools": b.Agent.Tools, "delegates": b.Agent.Delegates, "profile": profile, "model": model,
		"is_decision": len(b.Agent.Questions) > 0,
	}
	if b.AgentRev == 0 && len(b.Agent.Questions) > 0 {
		m["questions"] = b.Agent.Questions
	}
	out, _ := json.Marshal(m)
	return out
}
