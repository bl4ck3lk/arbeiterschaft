package api

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
	"github.com/jackc/pgx/v5"
)

// selectModel reuses an existing profile or saves the provider/model pair selected in a picker.
func (a *API) selectModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Connection int64  `json:"connection_id"`
		Model      string `json:"model"`
		Mode       string `json:"mode"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Model = strings.TrimSpace(in.Model)
	if in.Model == "" || len(in.Model) > 200 {
		fail(w, 400, "enter a model ID")
		return
	}
	var connFormat string
	if err := a.db().QueryRow(r.Context(), `SELECT api_format FROM connections WHERE id=$1`, in.Connection).Scan(&connFormat); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 400, "provider does not exist")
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
		fail(w, 400, "a System One provider only supports decision models")
		return
	}
	if connFormat == "anthropic" && mode == "decision" {
		fail(w, 400, "Anthropic connections do not support System One decision models")
		return
	}
	var name string
	err := a.db().QueryRow(r.Context(), `SELECT name FROM profiles WHERE connection_id=$1 AND model=$2 AND mode=$3 ORDER BY id LIMIT 1`, in.Connection, in.Model, mode).Scan(&name)
	if err == nil {
		writeJSON(w, 200, map[string]string{"profile": name})
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		serverErr(w, err)
		return
	}
	hashKey := fmt.Sprintf("%d:%s", in.Connection, in.Model)
	if mode == "decision" {
		hashKey = fmt.Sprintf("%d:decision:%s", in.Connection, in.Model)
	}
	name = fmt.Sprintf("model-%x", sha256.Sum256([]byte(hashKey)))[:60]
	err = a.db().QueryRow(r.Context(), `INSERT INTO profiles(name,connection_id,model,mode) VALUES($1,$2,$3,$4) ON CONFLICT(name) DO UPDATE SET name=profiles.name WHERE profiles.connection_id=excluded.connection_id AND profiles.model=excluded.model AND profiles.mode=excluded.mode RETURNING name`, name, in.Connection, in.Model, mode).Scan(&name)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"profile": name})
}

func (a *API) setTaskModel(w http.ResponseWriter, r *http.Request) {
	var in profileRef
	if !decode(w, r, &in) || !a.checkProfileExists(w, r, in.Profile) {
		return
	}
	taskID := r.PathValue("id")
	if in.Profile != "" {
		mode, err := a.profileMode(r.Context(), in.Profile)
		if err != nil {
			serverErr(w, err)
			return
		}
		questions, err := runtime.TaskQuestions(r.Context(), a.db(), taskID)
		if err != nil {
			serverErr(w, err)
			return
		}
		isDec := len(questions) > 0
		if isDec && mode != "decision" {
			fail(w, 400, "decision tasks require a System One model")
			return
		}
		if !isDec && mode == "decision" {
			fail(w, 400, "System One decision models can only be used on decision tasks and decision agents")
			return
		}
	}
	tx, err := a.RT.DB.Begin(r.Context())
	if err != nil {
		serverErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())
	var id string
	err = tx.QueryRow(r.Context(), `UPDATE tasks SET model_profile=$1 WHERE id=$2 RETURNING id`, in.Profile, taskID).Scan(&id)
	if err == nil {
		_, err = tx.Exec(r.Context(), `INSERT INTO task_events(task_id,type,payload) VALUES($1,'task.model_changed',jsonb_build_object('profile',$2::text))`, id, in.Profile)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		serverErr(w, err)
		return
	}
	a.RT.Hub.Saved(id)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
