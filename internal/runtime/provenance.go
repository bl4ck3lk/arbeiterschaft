package runtime

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

// fetchProvenance says why a web_fetch call may run without the owner's
// approval, or returns "" when it may not. Any error returns "", which keeps
// the approval.
//
//   - owner_message: the exact URL is in text the owner wrote in this task.
//   - search_result: the exact URL is in a web_search result of this task, and
//     the owner already approved a web_fetch to the same host in this task.
//
// A page can tell the agent to fetch a URL that carries task data. Such a URL
// is new, so it does not qualify. Search results alone are not enough: an
// attacker can get many static pages indexed and make the agent choose among
// them with a query built from task data. The host approval puts the owner in
// front of the first fetch from any such host.
func (rt *Runtime) fetchProvenance(ctx context.Context, taskID string, args json.RawMessage) string {
	a := map[string]json.RawMessage{}
	var u string
	if json.Unmarshal(args, &a) != nil || len(a) != 1 || json.Unmarshal(a["url"], &u) != nil || u == "" {
		return ""
	}
	found := func(query string, match func(string) bool) bool {
		rows, err := rt.DB.Query(ctx, query, taskID)
		if err != nil {
			return false
		}
		defer rows.Close()
		for rows.Next() {
			var text string
			if rows.Scan(&text) == nil && match(text) {
				return true
			}
		}
		return false
	}
	contains := func(extract func(string) []string) func(string) bool {
		return func(text string) bool { return slices.Contains(extract(text), u) }
	}
	if found(`SELECT input FROM tasks WHERE id=$1
		UNION ALL SELECT text FROM task_nudges WHERE task_id=$1
		UNION ALL SELECT answer FROM questions WHERE task_id=$1 AND answer IS NOT NULL`, contains(tools.URLsInText)) {
		return "owner_message"
	}
	host := hostOf(u)
	if host == "" {
		return ""
	}
	approved := found(`SELECT args->>'url' FROM tool_invocations WHERE task_id=$1 AND tool='web_fetch'
		AND decision_source='owner' AND status IN ('approved','running','succeeded','failed','outcome_unknown') AND args ? 'url'`,
		func(prior string) bool { return hostOf(prior) == host })
	if approved && found(`SELECT result FROM tool_invocations
		WHERE task_id=$1 AND tool='web_search' AND status='succeeded' AND result IS NOT NULL`, contains(tools.SearchResultURLs)) {
		return "search_result"
	}
	return ""
}

// hostOf returns the lower-case host name of an http or https URL, or "".
func hostOf(raw string) string {
	p, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(p.Hostname(), "."))
}
