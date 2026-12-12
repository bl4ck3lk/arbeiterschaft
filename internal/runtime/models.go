package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Profile is a resolved model profile with its decrypted connection key.
type Profile struct {
	ID           int64
	Name         string
	Model        string
	Mode         string // chat | decision
	ConnectionID int64
	Format       string
	BaseURL      string
	Key          string
}

// IsDecision reports whether this profile runs as a System One decision model.
func (p Profile) IsDecision() bool {
	return p.Mode == "decision" || p.Format == "systemone"
}

// ProfileChoice says which profile applies to an agent and why.
type ProfileChoice struct {
	Name   string `json:"profile"`
	Source string `json:"source"` // owner_override | agent_definition | app_default
}

// ChooseProfile resolves the owner override, then the agent definition, then
// the app default. A named profile that does not exist is an error: a broken
// explicit assignment is never replaced silently by a lower-priority one.
func (rt *Runtime) ChooseProfile(ctx context.Context, agent, declared string) (ProfileChoice, error) {
	get := func(key string) (string, error) {
		var v string
		err := rt.DB.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return v, err
	}
	candidates := []struct{ name, source string }{}
	if v, err := get("override:" + agent); err != nil {
		return ProfileChoice{}, err
	} else if v != "" {
		candidates = append(candidates, struct{ name, source string }{v, "owner_override"})
	}
	if declared != "" {
		candidates = append(candidates, struct{ name, source string }{declared, "agent_definition"})
	}
	if v, err := get("default_profile"); err != nil {
		return ProfileChoice{}, err
	} else if v != "" {
		candidates = append(candidates, struct{ name, source string }{v, "app_default"})
	}
	if len(candidates) == 0 {
		return ProfileChoice{}, errors.New("no model is configured; add a connection and profile in Settings")
	}
	c := candidates[0] // highest priority explicit choice
	var n int
	if err := rt.DB.QueryRow(ctx, `SELECT count(*) FROM profiles WHERE name=$1`, c.name).Scan(&n); err != nil {
		return ProfileChoice{}, err
	}
	if n == 0 {
		return ProfileChoice{}, fmt.Errorf("the %s assigns profile %q, which does not exist; fix it in Settings", sourceLabel(c.source), c.name)
	}
	return ProfileChoice{Name: c.name, Source: c.source}, nil
}

func sourceLabel(s string) string {
	return map[string]string{
		"owner_override":           "owner override",
		"agent_definition":         "agent definition",
		"app_default":              "app default",
		"default_decision_profile": "default decision model",
		"task_override":            "task model",
	}[s]
}

// ChooseDecisionProfile resolves a System One decision profile for a decision agent or task.
// Priority: owner override -> agent definition -> default_decision_profile -> app default (only if systemone).
func (rt *Runtime) ChooseDecisionProfile(ctx context.Context, agent, declared string) (ProfileChoice, error) {
	get := func(key string) (string, error) {
		var v string
		err := rt.DB.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return v, err
	}
	candidates := []struct{ name, source string }{}
	if agent != "" {
		if v, err := get("override:" + agent); err != nil {
			return ProfileChoice{}, err
		} else if v != "" {
			candidates = append(candidates, struct{ name, source string }{v, "owner_override"})
		}
	}
	if declared != "" {
		candidates = append(candidates, struct{ name, source string }{declared, "agent_definition"})
	}
	if v, err := get("default_decision_profile"); err != nil {
		return ProfileChoice{}, err
	} else if v != "" {
		candidates = append(candidates, struct{ name, source string }{v, "default_decision_profile"})
	}
	if len(candidates) == 0 {
		if v, err := get("default_profile"); err != nil {
			return ProfileChoice{}, err
		} else if v != "" {
			var mode string
			err := rt.DB.QueryRow(ctx, `SELECT CASE WHEN c.api_format='systemone' THEN 'decision' ELSE p.mode END FROM profiles p JOIN connections c ON c.id=p.connection_id WHERE p.name=$1`, v).Scan(&mode)
			if err == nil && mode == "decision" {
				return ProfileChoice{Name: v, Source: "app_default"}, nil
			}
		}
		return ProfileChoice{}, errors.New("no decision model is configured; select a decision model in Settings")
	}
	c := candidates[0]
	var mode string
	err := rt.DB.QueryRow(ctx, `SELECT CASE WHEN c.api_format='systemone' THEN 'decision' ELSE p.mode END FROM profiles p JOIN connections c ON c.id=p.connection_id WHERE p.name=$1`, c.name).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return ProfileChoice{}, fmt.Errorf("the %s assigns profile %q, which does not exist; fix it in Settings", sourceLabel(c.source), c.name)
	}
	if err != nil {
		return ProfileChoice{}, err
	}
	if mode != "decision" {
		return ProfileChoice{}, fmt.Errorf("the %s assigns profile %q (%s), which is not a decision model; choose a System One decision model in Settings", sourceLabel(c.source), c.name, mode)
	}
	return ProfileChoice{Name: c.name, Source: c.source}, nil
}

// ChooseDecisionRunProfile applies task overrides for root decision runs, otherwise resolves via ChooseDecisionProfile.
func (rt *Runtime) ChooseDecisionRunProfile(ctx context.Context, task, kind, agent, declared string) (ProfileChoice, error) {
	if kind == "root" {
		var name string
		if err := rt.DB.QueryRow(ctx, `SELECT model_profile FROM tasks WHERE id=$1`, task).Scan(&name); err != nil {
			return ProfileChoice{}, err
		}
		if name != "" {
			var mode string
			err := rt.DB.QueryRow(ctx, `SELECT CASE WHEN c.api_format='systemone' THEN 'decision' ELSE p.mode END FROM profiles p JOIN connections c ON c.id=p.connection_id WHERE p.name=$1`, name).Scan(&mode)
			if errors.Is(err, pgx.ErrNoRows) {
				return ProfileChoice{}, fmt.Errorf("the task model assigns profile %q, which does not exist; fix it in Settings", name)
			}
			if err != nil {
				return ProfileChoice{}, err
			}
			if mode != "decision" {
				return ProfileChoice{}, fmt.Errorf("the task model assigns profile %q (%s), which is not a decision model; choose a System One decision model in Settings", name, mode)
			}
			return ProfileChoice{Name: name, Source: "task_override"}, nil
		}
	}
	return rt.ChooseDecisionProfile(ctx, agent, declared)
}

// LoadProfile reads a profile and decrypts its connection key.
func (rt *Runtime) LoadProfile(ctx context.Context, name string) (Profile, error) {
	var p Profile
	var sealed []byte
	var keyEnv string
	err := rt.DB.QueryRow(ctx, `SELECT p.id, p.name, p.model, p.mode, c.id, c.api_format, c.base_url, c.key_ciphertext, c.key_env
		FROM profiles p JOIN connections c ON c.id = p.connection_id WHERE p.name=$1`, name).
		Scan(&p.ID, &p.Name, &p.Model, &p.Mode, &p.ConnectionID, &p.Format, &p.BaseURL, &sealed, &keyEnv)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return p, fmt.Errorf("model profile %q no longer exists; choose another model", name)
		}
		return p, err
	}
	if p.Format == "systemone" {
		p.Mode = "decision"
	}
	if p.Mode == "decision" && p.Format != "scripted" {
		p.Format = "systemone"
	}
	p.Key, err = rt.ConnectionKey(sealed, keyEnv)
	return p, err
}

// ChooseRunProfile applies task overrides only to the root run. Delegates keep their own models.
func (rt *Runtime) ChooseRunProfile(ctx context.Context, task, kind, agent, declared string) (ProfileChoice, error) {
	if kind == "root" {
		var name string
		if err := rt.DB.QueryRow(ctx, `SELECT model_profile FROM tasks WHERE id=$1`, task).Scan(&name); err != nil {
			return ProfileChoice{}, err
		}
		if name != "" {
			return ProfileChoice{Name: name, Source: "task_override"}, nil
		}
	}
	return rt.ChooseProfile(ctx, agent, declared)
}
