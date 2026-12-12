// Package api holds the owner-facing JSON API. Authentication and origin
// checks run in the server package before any handler here.
package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type API struct {
	RT *runtime.Runtime
	// SessionLive, when set, reports whether the request's session is still valid. Open event
	// streams ask it every few seconds, so a revoked or expired session loses its stream.
	SessionLive func(*http.Request) bool
}

func (a *API) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/provider-key-envs", a.providerKeyEnvs)
	m.HandleFunc("POST /api/provider-setup", a.providerSetup)
	m.HandleFunc("GET /api/connections", a.listConnections)
	m.HandleFunc("POST /api/connections", a.createConnection)
	m.HandleFunc("PUT /api/connections/{id}", a.updateConnection)
	m.HandleFunc("DELETE /api/connections/{id}", a.deleteConnection)
	m.HandleFunc("GET /api/connections/{id}/models", a.discoverModels)
	m.HandleFunc("GET /api/profiles", a.listProfiles)
	m.HandleFunc("POST /api/profiles", a.saveProfile)
	m.HandleFunc("PUT /api/profiles/{id}", a.saveProfile)
	m.HandleFunc("DELETE /api/profiles/{id}", a.deleteProfile)
	m.HandleFunc("POST /api/profiles/{id}/test", a.testProfile)
	m.HandleFunc("GET /api/settings", a.getSettings)
	m.HandleFunc("PUT /api/settings/default-profile", a.setDefaultProfile)
	m.HandleFunc("PUT /api/settings/default-decision-profile", a.setDefaultDecisionProfile)
	m.HandleFunc("PUT /api/settings/override/{agent}", a.setOverride)
	m.HandleFunc("GET /api/agents/{name}/profile", a.effectiveProfile)
	m.HandleFunc("GET /api/definitions", a.listDefinitions)
	m.HandleFunc("POST /api/definitions/{kind}", a.createDefinition)
	m.HandleFunc("GET /api/definitions/{kind}/{name}", a.getDefinition)
	m.HandleFunc("PUT /api/definitions/{kind}/{name}", a.saveDefinition)
	m.HandleFunc("GET /api/definitions/{kind}/{name}/revisions/{rev}", a.getRevision)
	m.HandleFunc("GET /api/tools", a.listTools)
	m.HandleFunc("GET /api/mcp-servers", a.listMCP)
	m.HandleFunc("POST /api/mcp-servers", a.addMCP)
	m.HandleFunc("POST /api/mcp-servers/{id}/refresh", a.refreshMCP)
	m.HandleFunc("DELETE /api/mcp-servers/{id}", a.deleteMCP)
	m.HandleFunc("POST /api/invocations/{id}/decide", a.decide)
	m.HandleFunc("GET /api/settings/budget", a.getBudgetSettings)
	m.HandleFunc("PUT /api/settings/budget", a.setBudgetSettings)
	m.HandleFunc("PUT /api/settings/search-key", a.setSearchKey)
	m.HandleFunc("GET /api/network", a.listNetwork)
	m.HandleFunc("POST /api/tasks/{id}/cancel", a.cancelTask)
	m.HandleFunc("POST /api/tasks/{id}/retry", a.retryTask)
	m.HandleFunc("POST /api/tasks/{id}/pause", a.pauseTask)
	m.HandleFunc("POST /api/tasks/{id}/resume", a.resumeTask)
	m.HandleFunc("POST /api/tasks/{id}/nudge", a.nudgeTask)
	m.HandleFunc("POST /api/questions/{id}/answer", a.answerQuestion)
	m.HandleFunc("POST /api/tasks/{id}/raise-limit", a.raiseLimit)
	m.HandleFunc("GET /api/tasks", a.listTasks)
	m.HandleFunc("PUT /api/tasks/{id}/model", a.setTaskModel)
	m.HandleFunc("POST /api/model-selection", a.selectModel)
	m.HandleFunc("POST /api/tasks", a.createTask)
	m.HandleFunc("GET /api/tasks/{id}", a.getTask)
	m.HandleFunc("GET /api/tasks/{id}/stream", a.stream)
	return m
}

func (a *API) db() runtimeDB { return a.RT.DB }

type runtimeDB = interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func serverErr(w http.ResponseWriter, err error) {
	if isUnique(err) {
		fail(w, http.StatusConflict, "that name is already in use")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	fail(w, http.StatusInternalServerError, "internal error")
}

func isUnique(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		fail(w, http.StatusBadRequest, "bad request body")
		return false
	}
	return true
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,59}$`)

// ---- connections ----

type connection struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Format       string `json:"api_format"`
	BaseURL      string `json:"base_url"`
	HasKey       bool   `json:"has_key"`
	Profiles     int    `json:"profiles"`
	KeyEnv       string `json:"key_env"`
	KeyAvailable bool   `json:"key_available"`
}

func (a *API) listConnections(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db().Query(r.Context(), `SELECT c.id, c.name, c.api_format, c.base_url, c.key_ciphertext IS NOT NULL,
		(SELECT count(*) FROM profiles p WHERE p.connection_id=c.id), c.key_env FROM connections c ORDER BY c.name`)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer rows.Close()
	out := []connection{}
	for rows.Next() {
		var c connection
		if err := rows.Scan(&c.ID, &c.Name, &c.Format, &c.BaseURL, &c.HasKey, &c.Profiles, &c.KeyEnv); err != nil {
			serverErr(w, err)
			return
		}
		c.KeyAvailable = c.HasKey
		if c.KeyEnv != "" {
			_, err := runtime.ProviderEnvKey(c.KeyEnv)
			c.KeyAvailable = err == nil
		}
		out = append(out, c)
	}
	writeJSON(w, 200, out)
}

type connIn struct {
	Name     string  `json:"name"`
	Format   string  `json:"api_format"`
	BaseURL  string  `json:"base_url"`
	Key      *string `json:"key"` // set or rotate when non-nil
	KeyEnv   *string `json:"key_env"`
	ClearKey bool    `json:"clear_key"` // remove the key
}

func (a *API) validateConn(w http.ResponseWriter, c connIn, creating bool) bool {
	if c.KeyEnv != nil && *c.KeyEnv != "" {
		if c.ClearKey || (c.Key != nil && *c.Key != "") {
			fail(w, 400, "choose one credential source")
			return false
		}
		if _, err := runtime.ProviderEnvKey(*c.KeyEnv); err != nil {
			fail(w, 400, err.Error())
			return false
		}
	}

	if !nameRe.MatchString(c.Name) {
		fail(w, 400, "name must be 1-60 letters, digits, spaces, dots, dashes or underscores")
		return false
	}
	if creating {
		ok := c.Format == "openai" || c.Format == "anthropic" || c.Format == "systemone" || (c.Format == "scripted" && a.RT.ScriptedEnabled)
		if !ok {
			fail(w, 400, "api_format must be openai, anthropic or systemone")
			return false
		}
	}
	if c.Format != "scripted" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" {
			fail(w, 400, "base_url must be an http(s) URL without credentials, for example https://api.openai.com")
			return false
		}
		if blockedHost(u.Hostname()) {
			fail(w, 400, "base_url points at a blocked address (link-local, metadata, unspecified), which is not allowed")
			return false
		}
		if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/v1") {
			fail(w, 400, "base_url must not end in /v1; the app adds the API path")
			return false
		}
	}
	return true
}

// blockedHost rejects literal link-local addresses (cloud metadata) and the
// well-known metadata names. A hostname that resolves to such an address
// is refused later, when the connection is made (llm.SafeClient).
func blockedHost(h string) bool {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "metadata.google.internal" || h == "metadata" {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(h, "[]"))
	return err == nil && llm.BlockedAddr(ip)
}

func (a *API) sealKey(k string) ([]byte, error) {
	return a.RT.Keys.Seal([]byte(k), "connections.key_ciphertext")
}

func (a *API) createConnection(w http.ResponseWriter, r *http.Request) {
	var in connIn
	if !decode(w, r, &in) || !a.validateConn(w, in, true) {
		return
	}
	var sealed []byte
	if in.Key != nil && *in.Key != "" {
		var err error
		if sealed, err = a.sealKey(*in.Key); err != nil {
			serverErr(w, err)
			return
		}
	}
	var id int64
	err := a.db().QueryRow(r.Context(), `INSERT INTO connections (name, api_format, base_url, key_ciphertext, key_env) VALUES ($1,$2,$3,$4,$5) RETURNING id`,
		in.Name, in.Format, strings.TrimRight(in.BaseURL, "/"), sealed, envValue(in.KeyEnv)).Scan(&id)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (a *API) updateConnection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	var in connIn
	if !ok || !decode(w, r, &in) {
		return
	}
	var format, oldBase string
	var hasKey bool
	if err := a.db().QueryRow(r.Context(), `SELECT api_format, base_url, (key_ciphertext IS NOT NULL OR key_env <> '') FROM connections WHERE id=$1`, id).Scan(&format, &oldBase, &hasKey); err != nil {
		serverErr(w, err)
		return
	}
	in.Format = format // the API format cannot change
	if !a.validateConn(w, in, false) {
		return
	}
	// The stored key is sent to base_url. Pointing the connection elsewhere
	// must not carry the old key along: the key has to be entered again.
	// A connection without a key (a local server) has nothing to carry.
	if strings.TrimRight(in.BaseURL, "/") != oldBase && hasKey && !in.ClearKey && (in.Key == nil || *in.Key == "") && (in.KeyEnv == nil || *in.KeyEnv == "") {
		fail(w, 400, "changing the base URL requires entering the API key again")
		return
	}
	// Seal first, then change URL and key in one statement, so the URL never
	// moves without its key.
	replaceKey := in.ClearKey || in.KeyEnv != nil
	var sealed []byte
	if in.Key != nil && *in.Key != "" {
		var err error
		if sealed, err = a.sealKey(*in.Key); err != nil {
			serverErr(w, err)
			return
		}
		replaceKey = true
	}
	_, err := a.db().Exec(r.Context(), `UPDATE connections SET name=$1, base_url=$2,
		key_ciphertext = CASE WHEN $3 THEN $4 ELSE key_ciphertext END,
		key_env = CASE WHEN $3 THEN $6 ELSE key_env END WHERE id=$5`,
		in.Name, strings.TrimRight(in.BaseURL, "/"), replaceKey, sealed, id, envValue(in.KeyEnv))
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (a *API) deleteConnection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		return
	}
	if _, err := a.db().Exec(r.Context(), `DELETE FROM connections WHERE id=$1`, id); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23503" {
			fail(w, 409, "profiles still use this connection")
			return
		}
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (a *API) discoverModels(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		return
	}
	var format, base, keyEnv string
	var sealed []byte
	if err := a.db().QueryRow(r.Context(), `SELECT api_format, base_url, key_ciphertext, key_env FROM connections WHERE id=$1`, id).Scan(&format, &base, &sealed, &keyEnv); err != nil {
		serverErr(w, err)
		return
	}
	key, err := a.RT.ConnectionKey(sealed, keyEnv)
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	a.modelList(w, r, format, base, key)
}

func isDecisionModelID(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(m, "typesafe/") || strings.Contains(m, "/jev-") || strings.HasPrefix(m, "jev-") || m == "jev"
}

func (a *API) modelList(w http.ResponseWriter, r *http.Request, format, base, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	wantDecision := format == "systemone" || r.URL.Query().Get("mode") == "decision"
	if format == "anthropic" && wantDecision {
		writeJSON(w, 200, map[string]any{"models": []string{}})
		return
	}
	endpoint := strings.TrimRight(base, "/") + "/v1/models"
	if !wantDecision && r.URL.Query().Get("tools") == "true" && base == "https://openrouter.ai/api" {
		endpoint += "?supported_parameters=tools"
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	switch format {
	case "openai", "systemone":
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	case "anthropic":
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	default:
		writeJSON(w, 200, map[string]any{"models": []string{"scripted"}})
		return
	}
	resp, err := llm.SafeClient().Do(req)
	if err != nil {
		fail(w, 502, "could not reach the provider: enter the model ID by hand")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		fail(w, 502, fmt.Sprintf("the provider answered HTTP %d: enter the model ID by hand", resp.StatusCode))
		return
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		fail(w, 502, "the provider's model list was not understood: enter the model ID by hand")
		return
	}
	ids := []string{}
	for _, m := range body.Data {
		ids = append(ids, m.ID)
	}
	if base == "https://openrouter.ai/api" {
		if wantDecision {
			filtered := []string{}
			for _, id := range ids {
				if isDecisionModelID(id) || strings.Contains(strings.ToLower(id), "jev") {
					filtered = append(filtered, id)
				}
			}
			if len(filtered) == 0 {
				filtered = []string{"typesafe/jev-1.14"}
			}
			ids = filtered
		} else {
			filtered := make([]string, 0, len(ids))
			for _, id := range ids {
				if !isDecisionModelID(id) {
					filtered = append(filtered, id)
				}
			}
			ids = filtered
		}
	}
	writeJSON(w, 200, map[string]any{"models": ids})
}

// ---- profiles ----

type profile struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	ConnectionID int64  `json:"connection_id"`
	Model        string `json:"model"`
	Mode         string `json:"mode"`
}

func (a *API) listProfiles(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db().Query(r.Context(), `SELECT p.id, p.name, p.connection_id, p.model,
		CASE WHEN c.api_format='systemone' THEN 'decision' ELSE p.mode END
		FROM profiles p JOIN connections c ON c.id=p.connection_id ORDER BY p.name`)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer rows.Close()
	out := []profile{}
	for rows.Next() {
		var p profile
		if err := rows.Scan(&p.ID, &p.Name, &p.ConnectionID, &p.Model, &p.Mode); err != nil {
			serverErr(w, err)
			return
		}
		out = append(out, p)
	}
	writeJSON(w, 200, out)
}

func (a *API) saveProfile(w http.ResponseWriter, r *http.Request) {
	var in profile
	if !decode(w, r, &in) {
		return
	}
	in.Model = strings.TrimSpace(in.Model)
	if !nameRe.MatchString(in.Name) || in.Model == "" || len(in.Model) > 200 {
		fail(w, 400, "profile needs a valid name and a model ID")
		return
	}
	var connFormat string
	if err := a.db().QueryRow(r.Context(), `SELECT api_format FROM connections WHERE id=$1`, in.ConnectionID).Scan(&connFormat); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 400, "unknown connection")
			return
		}
		serverErr(w, err)
		return
	}
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		if connFormat == "systemone" || isDecisionModelID(in.Model) {
			mode = "decision"
		} else {
			mode = "chat"
		}
	}
	if mode != "chat" && mode != "decision" {
		fail(w, 400, "mode must be chat or decision")
		return
	}
	if connFormat == "systemone" && mode != "decision" {
		fail(w, 400, "a System One connection only supports decision models")
		return
	}
	if connFormat == "anthropic" && mode == "decision" {
		fail(w, 400, "Anthropic connections do not support System One decision models")
		return
	}
	var err error
	if id, ok := pathID(r); ok {
		// RETURNING makes a missing profile surface as "no rows" (404), not as a success with a made-up id.
		err = a.db().QueryRow(r.Context(), `UPDATE profiles SET name=$1, connection_id=$2, model=$3, mode=$4 WHERE id=$5 RETURNING id`,
			in.Name, in.ConnectionID, in.Model, mode, id).Scan(&in.ID)
	} else {
		err = a.db().QueryRow(r.Context(), `INSERT INTO profiles (name, connection_id, model, mode) VALUES ($1,$2,$3,$4) RETURNING id`,
			in.Name, in.ConnectionID, in.Model, mode).Scan(&in.ID)
	}
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23503" {
			fail(w, 400, "unknown connection")
			return
		}
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]int64{"id": in.ID})
}

func (a *API) deleteProfile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		return
	}
	var name string
	if err := a.db().QueryRow(r.Context(), `DELETE FROM profiles WHERE id=$1 RETURNING name`, id).Scan(&name); err != nil {
		serverErr(w, err)
		return
	}
	// Explicit assignments to this profile now show as broken in Settings.
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// testProfile sends a small request that requires a tool call, using the
// exact connection, key and model of the profile.
func (a *API) testProfile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		return
	}
	var name string
	if err := a.db().QueryRow(r.Context(), `SELECT name FROM profiles WHERE id=$1`, id).Scan(&name); err != nil {
		serverErr(w, err)
		return
	}
	p, err := a.RT.LoadProfile(r.Context(), name)
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	if p.Format == "scripted" && !a.RT.ScriptedEnabled {
		fail(w, 409, "scripted connections are disabled in this build")
		return
	}
	client, err := a.RT.NewClient(p)
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	effectiveFormat := p.Format
	if p.IsDecision() {
		effectiveFormat = "systemone"
	}
	res := testModel(r.Context(), client, effectiveFormat, p.Model)
	writeJSON(w, 200, res)
}

func testModel(parent context.Context, client llm.Client, format, model string) map[string]any {
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	if format == "systemone" {
		resp, err := client.Stream(ctx, llm.Request{
			Model:     model,
			Messages:  []llm.Message{{Role: "user", Text: "ping"}},
			Questions: map[string]llm.Question{"ok": {Type: "noul", Instructions: "Is the input non-empty?"}},
			NoTools:   true,
		}, nil)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error(), "model": model}
		}
		var parsed map[string]any
		if json.Unmarshal([]byte(resp.Text), &parsed) != nil || parsed["answers"] == nil {
			return map[string]any{"ok": false, "error": "the model did not return a valid System One answers object", "model": model}
		}
		return map[string]any{"ok": true, "model": model, "usage": resp.Usage}
	}
	resp, err := client.Stream(ctx, llm.Request{Model: model, MaxTokens: 200,
		Messages: []llm.Message{{Role: "user", Text: "Call the connection_test tool once with {\"ok\": true}. Do not write any other text."}},
		Tools: []llm.ToolDef{{Name: "connection_test", Description: "Reports that the connection works.",
			Schema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)}}}, nil)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "model": model}
	}
	called := false
	for _, tc := range resp.ToolCalls {
		called = called || tc.Name == "connection_test"
	}
	res := map[string]any{"ok": called, "model": model, "usage": resp.Usage}
	if !called {
		res["error"] = "the model answered without calling the tool; choose a model that supports tool calls"
	}
	return res
}

// ---- settings ----

func (a *API) setting(ctx context.Context, key string) (string, error) {
	var v string
	err := a.db().QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (a *API) putSetting(ctx context.Context, key, value string) error {
	if value == "" {
		_, err := a.db().Exec(ctx, `DELETE FROM settings WHERE key=$1`, key)
		return err
	}
	_, err := a.db().Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (a *API) getSettings(w http.ResponseWriter, r *http.Request) {
	def, err := a.setting(r.Context(), "default_profile")
	if err != nil {
		serverErr(w, err)
		return
	}
	decDef, err := a.setting(r.Context(), "default_decision_profile")
	if err != nil {
		serverErr(w, err)
		return
	}
	rows, err := a.db().Query(r.Context(), `SELECT substr(key, 10), value FROM settings WHERE key LIKE 'override:%' ORDER BY key`)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer rows.Close()
	ov := map[string]string{}
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		ov[k] = v
	}
	search, err := a.setting(r.Context(), tools.SearchKeySetting)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"default_profile": def, "default_decision_profile": decDef, "overrides": ov, "scripted_enabled": a.RT.ScriptedEnabled,
		"search_key_set": search != ""})
}

// setSearchKey stores the Brave Search key for web_search, sealed. An empty key removes it.
func (a *API) setSearchKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Key = strings.TrimSpace(in.Key)
	if len(in.Key) > 512 || strings.ContainsAny(in.Key, "\r\n") {
		fail(w, 400, "the search key must be one line of at most 512 characters")
		return
	}
	value := ""
	if in.Key != "" {
		sealed, err := a.RT.Keys.Seal([]byte(in.Key), tools.SearchKeyAAD)
		if err != nil {
			serverErr(w, err)
			return
		}
		value = base64.StdEncoding.EncodeToString(sealed)
	}
	if err := a.putSetting(r.Context(), tools.SearchKeySetting, value); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"search_key_set": in.Key != ""})
}

type profileRef struct {
	Profile string `json:"profile"` // empty clears
}

func (a *API) checkProfileExists(w http.ResponseWriter, r *http.Request, name string) bool {
	if name == "" {
		return true
	}
	var n int
	if err := a.db().QueryRow(r.Context(), `SELECT count(*) FROM profiles WHERE name=$1`, name).Scan(&n); err != nil {
		serverErr(w, err)
		return false
	}
	if n == 0 {
		fail(w, 400, "unknown profile")
		return false
	}
	return true
}

func (a *API) profileMode(ctx context.Context, name string) (string, error) {
	var mode string
	err := a.db().QueryRow(ctx, `SELECT CASE WHEN c.api_format='systemone' THEN 'decision' ELSE p.mode END FROM profiles p JOIN connections c ON c.id=p.connection_id WHERE p.name=$1`, name).Scan(&mode)
	return mode, err
}

func (a *API) setDefaultProfile(w http.ResponseWriter, r *http.Request) {
	var in profileRef
	if !decode(w, r, &in) || !a.checkProfileExists(w, r, in.Profile) {
		return
	}
	if in.Profile != "" {
		mode, err := a.profileMode(r.Context(), in.Profile)
		if err != nil {
			serverErr(w, err)
			return
		}
		if mode == "decision" {
			fail(w, 400, "System One models cannot be the default chat model; set Default decision model instead")
			return
		}
	}
	if err := a.putSetting(r.Context(), "default_profile", in.Profile); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (a *API) setDefaultDecisionProfile(w http.ResponseWriter, r *http.Request) {
	var in profileRef
	if !decode(w, r, &in) || !a.checkProfileExists(w, r, in.Profile) {
		return
	}
	if in.Profile != "" {
		mode, err := a.profileMode(r.Context(), in.Profile)
		if err != nil {
			serverErr(w, err)
			return
		}
		if mode != "decision" {
			fail(w, 400, "default decision model must be a System One decision model")
			return
		}
	}
	if err := a.putSetting(r.Context(), "default_decision_profile", in.Profile); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (a *API) setOverride(w http.ResponseWriter, r *http.Request) {
	var in profileRef
	if !decode(w, r, &in) || !a.checkProfileExists(w, r, in.Profile) {
		return
	}
	agent := r.PathValue("agent")
	if len(agent) > 40 {
		fail(w, 400, "bad agent")
		return
	}
	if err := a.putSetting(r.Context(), "override:"+agent, in.Profile); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// effectiveProfile shows which profile an agent uses and where that came from.
func (a *API) effectiveProfile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	declared := ""
	isDec := false
	if d, _, err := defs.Current(r.Context(), a.RT.DB, "agent", name); err == nil {
		declared = d.ModelProfile
		isDec = len(d.Questions) > 0
	}
	var c runtime.ProfileChoice
	var err error
	if isDec {
		c, err = a.RT.ChooseDecisionProfile(r.Context(), name, declared)
	} else {
		c, err = a.RT.ChooseProfile(r.Context(), name, declared)
	}
	if err != nil {
		writeJSON(w, 200, map[string]any{"error": err.Error(), "declared": declared, "is_decision": isDec})
		return
	}
	var model string
	if err := a.db().QueryRow(r.Context(), `SELECT model FROM profiles WHERE name=$1`, c.Name).Scan(&model); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"profile": c.Name, "model": model, "source": c.Source, "declared": declared, "is_decision": isDec})
}
