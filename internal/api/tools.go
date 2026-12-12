package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

func (a *API) listTools(w http.ResponseWriter, r *http.Request) {
	all, err := a.RT.Tools.All(r.Context())
	if err != nil {
		serverErr(w, err)
		return
	}
	type row struct {
		Identity    string `json:"identity"`
		Description string `json:"description"`
		Source      string `json:"source"`
		Available   bool   `json:"available"`
		Reason      string `json:"reason,omitempty"`
		Default     string `json:"default"`
	}
	out := []row{}
	for _, t := range all {
		out = append(out, row{t.Identity, t.Description, t.Source, t.Available, t.Reason, string(t.Default)})
	}
	writeJSON(w, 200, out)
}

type mcpRow struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	URL         string     `json:"url"`
	HasToken    bool       `json:"has_token"`
	Status      string     `json:"status"`
	LastError   *string    `json:"last_error"`
	LastChecked *time.Time `json:"last_checked"`
	Tools       int        `json:"tools"`
}

func (a *API) listMCP(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db().Query(r.Context(), `SELECT s.id, s.name, s.url, s.token_ciphertext IS NOT NULL, s.status, s.last_error, s.last_checked,
		(SELECT count(*) FROM mcp_tools t WHERE t.server_id=s.id) FROM mcp_servers s ORDER BY s.name`)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer rows.Close()
	out := []mcpRow{}
	for rows.Next() {
		var x mcpRow
		if err := rows.Scan(&x.ID, &x.Name, &x.URL, &x.HasToken, &x.Status, &x.LastError, &x.LastChecked, &x.Tools); err != nil {
			serverErr(w, err)
			return
		}
		out = append(out, x)
	}
	writeJSON(w, 200, out)
}

// addMCP registers a server while the app runs and discovers its tools. The
// URL cannot be edited later: to point elsewhere, delete and add again, with
// the token entered again.
func (a *API) addMCP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	if !decode(w, r, &in) {
		return
	}
	u, err := url.Parse(in.URL)
	if !tools.ServerNameRe.MatchString(in.Name) {
		fail(w, 400, "name must be lowercase letters, digits and dashes, starting with a letter")
		return
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || blockedHost(u.Hostname()) {
		fail(w, 400, "url must be an http(s) URL without credentials, and not a link-local or metadata address")
		return
	}
	var sealed []byte
	if in.Token != "" {
		if sealed, err = a.RT.Keys.Seal([]byte(in.Token), "mcp_servers.token_ciphertext"); err != nil {
			serverErr(w, err)
			return
		}
	}
	var id int64
	if err := a.db().QueryRow(r.Context(), `INSERT INTO mcp_servers (name, url, token_ciphertext) VALUES ($1,$2,$3) RETURNING id`,
		in.Name, in.URL, sealed).Scan(&id); err != nil {
		serverErr(w, err)
		return
	}
	res := map[string]any{"id": id}
	if err := a.RT.Tools.Refresh(r.Context(), id); err != nil {
		res["warning"] = err.Error()
	}
	writeJSON(w, 201, res)
}

func (a *API) refreshMCP(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		return
	}
	if err := a.RT.Tools.Refresh(r.Context(), id); err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *API) deleteMCP(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		return
	}
	if _, err := a.db().Exec(r.Context(), `DELETE FROM mcp_servers WHERE id=$1`, id); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// decide answers a pending approval. The browser sends the hash of the
// arguments it showed; the decision applies only if they are unchanged.
func (a *API) decide(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	var in struct {
		Decision string `json:"decision"`
		Hash     string `json:"args_sha256"`
	}
	if !ok || !decode(w, r, &in) {
		return
	}
	if in.Decision != "approve" && in.Decision != "deny" {
		fail(w, 400, "decision must be approve or deny")
		return
	}
	err := a.RT.Decide(context.WithoutCancel(r.Context()), id, in.Decision == "approve", in.Hash, "owner")
	switch {
	case errors.Is(err, runtime.ErrNoInvocation):
		fail(w, 404, err.Error())
	case errors.Is(err, runtime.ErrDecided), errors.Is(err, runtime.ErrArgsChanged):
		fail(w, 409, err.Error())
	case err != nil:
		serverErr(w, err)
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
