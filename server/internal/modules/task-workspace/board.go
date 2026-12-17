package taskworkspace

import (
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

const defaultStaleAfter = 72 * time.Hour

func boardHandler(todos modapi.TodoPort, logf func(string, ...any)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if todos == nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		query, ok := boardQuery(r.URL.Query())
		if !ok {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		board, err := todos.WorkspaceBoard(r.Context(), query)
		if err != nil {
			logf("read board: %v", err)
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		if err := writeWorkspaceJSON(w, r, board); err != nil {
			logf("write board: %v", err)
		}
	}
}

func boardQuery(values url.Values) (modapi.WorkspaceBoardQuery, bool) {
	query := modapi.WorkspaceBoardQuery{
		Direction:    modapi.WorkspaceDirectionID(strings.TrimSpace(values.Get("direction"))),
		Repositories: repositoryFilter(values["repository"]),
	}
	if len(query.Repositories) == 1 {
		query.Repository = query.Repositories[0]
	}
	switch values.Get("include_open_children") {
	case "true":
		query.IncludeOpenChildren = true
	case "", "false":
	default:
		return query, false
	}
	stale := values.Get("stale")
	switch stale {
	case "true":
		query.StaleAfter = defaultStaleAfter
	case "", "false":
	default:
		return query, false
	}
	if raw := values.Get("stale_hours"); raw != "" {
		hours, err := strconv.ParseFloat(raw, 64)
		duration := hours * float64(time.Hour)
		if err != nil || !(duration >= 1 && duration < math.MaxInt64) {
			return query, false
		}
		if stale != "false" {
			query.StaleAfter = time.Duration(duration)
		}
	}
	return query, true
}

func repositoryFilter(values []string) []modapi.WorkspaceRepositoryID {
	var repos []modapi.WorkspaceRepositoryID
	seen := make(map[modapi.WorkspaceRepositoryID]struct{})
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			id := modapi.WorkspaceRepositoryID(strings.TrimSpace(part))
			if id == "" {
				continue
			}
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			repos = append(repos, id)
		}
	}
	return repos
}
