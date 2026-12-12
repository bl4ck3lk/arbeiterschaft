package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
)

func kindOf(w http.ResponseWriter, r *http.Request) (string, bool) {
	k := r.PathValue("kind")
	if k != "agent" && k != "skill" {
		fail(w, 404, "unknown definition kind")
		return "", false
	}
	return k, true
}

func (a *API) listDefinitions(w http.ResponseWriter, r *http.Request) {
	list, err := defs.List(r.Context(), a.RT.DB)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, list)
}

func (a *API) getDefinition(w http.ResponseWriter, r *http.Request) {
	kind, ok := kindOf(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	rev, body, err := defs.CurrentBody(r.Context(), a.RT.DB, kind, name)
	if err != nil {
		serverErr(w, err)
		return
	}
	hist, err := defs.History(r.Context(), a.RT.DB, kind, name)
	if err != nil {
		serverErr(w, err)
		return
	}
	out := map[string]any{"kind": kind, "name": name, "revision": rev, "body": body, "history": hist}
	if kind == "skill" {
		res, err := defs.Resources(r.Context(), a.RT.DB, rev)
		if err != nil {
			serverErr(w, err)
			return
		}
		out["resources"] = res
	}
	writeJSON(w, 200, out)
}

func (a *API) getRevision(w http.ResponseWriter, r *http.Request) {
	kind, ok := kindOf(w, r)
	if !ok {
		return
	}
	rev, err := strconv.ParseInt(r.PathValue("rev"), 10, 64)
	if err != nil {
		fail(w, 404, "not found")
		return
	}
	body, err := defs.Body(r.Context(), a.RT.DB, kind, r.PathValue("name"), rev)
	if err != nil {
		serverErr(w, err)
		return
	}
	out := map[string]any{"revision": rev, "body": body}
	if kind == "skill" {
		res, err := defs.Resources(r.Context(), a.RT.DB, rev)
		if err != nil {
			serverErr(w, err)
			return
		}
		out["resources"] = res
	}
	writeJSON(w, 200, out)
}

type defIn struct {
	Name         string           `json:"name"`
	Body         string           `json:"body"`
	BaseRevision int64            `json:"base_revision"`
	Resources    *[]defs.Resource `json:"resources,omitempty"`
}

func decodeDef(w http.ResponseWriter, r *http.Request, kind string, v any) bool {
	limit := int64(64 << 10)
	if kind == "skill" {
		limit = 2 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		fail(w, http.StatusBadRequest, "bad request body")
		return false
	}
	return true
}

func (a *API) defError(w http.ResponseWriter, r *http.Request, kind string, err error) {
	var ce *defs.ConflictError
	var ve *defs.ValidationError
	switch {
	case errors.As(err, &ce):
		latest := map[string]any{"revision": ce.Latest, "body": ce.LatestBody}
		if kind == "skill" {
			if res, rerr := defs.Resources(r.Context(), a.RT.DB, ce.Latest); rerr == nil {
				latest["resources"] = res
			}
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": ce.Error(), "latest": latest})
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the definition is not valid", "problems": ve.Problems})
	default:
		serverErr(w, err)
	}
}

func (a *API) createDefinition(w http.ResponseWriter, r *http.Request) {
	kind, ok := kindOf(w, r)
	var in defIn
	if !ok || !decodeDef(w, r, kind, &in) {
		return
	}
	if !a.toolNamesKnown(w, r, kind, in.Name, in.Body) {
		return
	}
	var res []defs.Resource
	if in.Resources != nil {
		res = *in.Resources
	}
	rev, err := defs.CreateWithResources(r.Context(), a.RT.DB, kind, in.Name, in.Body, res, "owner")
	if err != nil {
		a.defError(w, r, kind, err)
		return
	}
	writeJSON(w, 201, map[string]any{"revision": rev})
}

func (a *API) saveDefinition(w http.ResponseWriter, r *http.Request) {
	kind, ok := kindOf(w, r)
	var in defIn
	if !ok || !decodeDef(w, r, kind, &in) {
		return
	}
	if !a.toolNamesKnown(w, r, kind, r.PathValue("name"), in.Body) {
		return
	}
	var rev int64
	var err error
	if in.Resources != nil {
		rev, err = defs.SaveWithResources(r.Context(), a.RT.DB, kind, r.PathValue("name"), in.Body, *in.Resources, true, "owner", in.BaseRevision)
	} else {
		rev, err = defs.Save(r.Context(), a.RT.DB, kind, r.PathValue("name"), in.Body, "owner", in.BaseRevision)
	}
	if err != nil {
		a.defError(w, r, kind, err)
		return
	}
	writeJSON(w, 200, map[string]any{"revision": rev})
}

// toolNamesKnown rejects a browser save that lists a tool name nothing has registered, so a typo shows up
// while the owner edits. Imports do not check: an MCP server can be added after its definitions.
// A body that does not parse is left to the normal validation.
func (a *API) toolNamesKnown(w http.ResponseWriter, r *http.Request, kind, name, body string) bool {
	d, err := defs.Parse(kind, name, body)
	if err != nil || len(d.Tools) == 0 {
		return true
	}
	found, err := a.RT.Tools.Lookup(r.Context(), d.Tools)
	if err != nil {
		serverErr(w, err)
		return false
	}
	var p []string
	for _, id := range d.Tools {
		if t := found[id]; t != nil && t.Source == "unknown" {
			p = append(p, fmt.Sprintf("tools: %q is not a registered tool. Check the name under Settings, External tools.", id))
		}
	}
	if len(p) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the definition is not valid", "problems": p})
		return false
	}
	return true
}
