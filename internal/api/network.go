package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

type egressRow struct {
	ID         int64     `json:"id"`
	Time       time.Time `json:"time"`
	Invocation *int64    `json:"invocation"`
	Task       *string   `json:"task"`
	Tool       string    `json:"tool"`
	Method     string    `json:"method"`
	URL        string    `json:"url"`
	Host       string    `json:"host"`
	Address    string    `json:"address"`
	Outcome    string    `json:"outcome"`
	Status     *int      `json:"status"`
	Error      string    `json:"error"`
	DurationMS int       `json:"duration_ms"`
}

type egressHost struct {
	Host     string    `json:"host"`
	Requests int       `json:"requests"`
	Refused  int       `json:"refused"`
	Failed   int       `json:"failed"`
	Tasks    int       `json:"tasks"`
	Last     time.Time `json:"last"`
}

// listNetwork returns the outbound requests that the web tools made, newest
// first, and one summary row per host. Query parameters filter both lists:
// host, task, tool and outcome. before (a row ID) pages back through requests.
func (a *API) listNetwork(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	outcome := q.Get("outcome")
	if outcome != "" && outcome != "response" && outcome != "refused" && outcome != "failed" {
		fail(w, 400, "outcome must be response, refused or failed")
		return
	}
	var before int64
	if s := q.Get("before"); s != "" {
		var err error
		if before, err = strconv.ParseInt(s, 10, 64); err != nil || before <= 0 {
			fail(w, 400, "before must be a positive row ID")
			return
		}
	}
	limit := 200
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 500 {
			fail(w, 400, "limit must be from 1 to 500")
			return
		}
		limit = n
	}
	// An empty parameter matches every row.
	filter := `($1 = '' OR host = $1) AND ($2 = '' OR task_id = $2) AND ($3 = '' OR tool = $3) AND ($4 = '' OR outcome = $4)`
	args := []any{strings.ToLower(strings.TrimSpace(q.Get("host"))), strings.TrimSpace(q.Get("task")), strings.TrimSpace(q.Get("tool")), outcome}

	rows, err := a.db().Query(r.Context(), `SELECT id, created_at, invocation_id, task_id, tool, method, url, host, address,
		outcome, status, error, duration_ms FROM egress_log WHERE `+filter+` AND ($5 = 0 OR id < $5) ORDER BY id DESC LIMIT $6`,
		append(args, before, limit)...)
	if err != nil {
		serverErr(w, err)
		return
	}
	reqs := []egressRow{}
	for rows.Next() {
		var e egressRow
		if err := rows.Scan(&e.ID, &e.Time, &e.Invocation, &e.Task, &e.Tool, &e.Method, &e.URL, &e.Host, &e.Address,
			&e.Outcome, &e.Status, &e.Error, &e.DurationMS); err != nil {
			rows.Close()
			serverErr(w, err)
			return
		}
		reqs = append(reqs, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		serverErr(w, err)
		return
	}

	hrows, err := a.db().Query(r.Context(), `SELECT host, count(*), count(*) FILTER (WHERE outcome='refused'),
		count(*) FILTER (WHERE outcome='failed'), count(DISTINCT task_id), max(created_at)
		FROM egress_log WHERE `+filter+` GROUP BY host ORDER BY max(created_at) DESC LIMIT 500`, args...)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer hrows.Close()
	hosts := []egressHost{}
	for hrows.Next() {
		var h egressHost
		if err := hrows.Scan(&h.Host, &h.Requests, &h.Refused, &h.Failed, &h.Tasks, &h.Last); err != nil {
			serverErr(w, err)
			return
		}
		hosts = append(hosts, h)
	}
	if err := hrows.Err(); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"requests": reqs, "hosts": hosts})
}
