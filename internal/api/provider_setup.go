package api

import (
	"net/http"
	"strings"

	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

func envValue(name *string) string {
	if name == nil {
		return ""
	}
	return *name
}

func (a *API) providerKeyEnvs(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, name := range runtime.ProviderEnvNames() {
		_, err := runtime.ProviderEnvKey(name)
		out = append(out, map[string]any{"name": name, "available": err == nil})
	}
	writeJSON(w, 200, out)
}

// providerSetup tests before committing any setup data. Discovery never saves it.
func (a *API) providerSetup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		connIn
		Model  string `json:"model"`
		Action string `json:"action"`
	}
	if !decode(w, r, &in) || !a.validateConn(w, in.connIn, true) {
		return
	}
	key := ""
	if in.Key != nil {
		key = *in.Key
	}
	if envValue(in.KeyEnv) != "" {
		var err error
		key, err = runtime.ProviderEnvKey(*in.KeyEnv)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
	}
	base := strings.TrimRight(in.BaseURL, "/")
	if in.Action == "models" {
		if in.Format != "systemone" {
			r.URL.RawQuery = "tools=true"
		}
		a.modelList(w, r, in.Format, base, key)
		return
	}
	if in.Action != "save" {
		fail(w, 400, "action must be models or save")
		return
	}
	in.Model = strings.TrimSpace(in.Model)
	if in.Model == "" || len(in.Model) > 200 {
		fail(w, 400, "enter a model ID")
		return
	}
	var exists bool
	if err := a.db().QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM connections WHERE name=$1 UNION ALL SELECT 1 FROM profiles WHERE name=$1)`, in.Name).Scan(&exists); err != nil {
		serverErr(w, err)
		return
	}
	if exists {
		fail(w, 409, "that name is already used; choose another name")
		return
	}
	isDec := in.Format == "systemone" || (in.Format == "openai" && isDecisionModelID(in.Model))
	mode := "chat"
	clientFormat := in.Format
	if isDec {
		mode = "decision"
		clientFormat = "systemone"
	}
	client, err := a.RT.NewClient(runtime.Profile{Format: clientFormat, Mode: mode, BaseURL: base, Key: key, Model: in.Model})
	if err != nil {
		fail(w, 400, "could not create the provider client")
		return
	}
	result := testModel(r.Context(), client, clientFormat, in.Model)
	if result["ok"] != true {
		writeJSON(w, 200, result)
		return
	}
	var sealed []byte
	if key != "" && envValue(in.KeyEnv) == "" {
		sealed, err = a.sealKey(key)
		if err != nil {
			serverErr(w, err)
			return
		}
	}
	tx, err := a.RT.DB.Begin(r.Context())
	if err != nil {
		serverErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())
	var id int64
	err = tx.QueryRow(r.Context(), `INSERT INTO connections(name,api_format,base_url,key_ciphertext,key_env) VALUES($1,$2,$3,$4,$5) RETURNING id`, in.Name, in.Format, base, sealed, envValue(in.KeyEnv)).Scan(&id)
	if err == nil {
		_, err = tx.Exec(r.Context(), `INSERT INTO profiles(name,connection_id,model,mode) VALUES($1,$2,$3,$4)`, in.Name, id, in.Model, mode)
	}
	if err == nil {
		settingKey := "default_profile"
		if isDec {
			settingKey = "default_decision_profile"
		}
		_, err = tx.Exec(r.Context(), `INSERT INTO settings(key,value) VALUES($1,$2) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE settings.value=''`, settingKey, in.Name)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 201, result)
}
