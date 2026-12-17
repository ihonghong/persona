package taskworkspace

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

func historyHandler(todos modapi.TodoPort, logf func(string, ...any)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if todos == nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		query, ok := historyQuery(r.URL.RawQuery)
		if !ok {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		page, more, err := todos.WorkspaceHistory(r.Context(), query)
		if err != nil {
			logf("read history: %v", err)
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		if more && len(page.Items) > 0 {
			last := page.Items[len(page.Items)-1]
			page.NextCursor = base64.RawURLEncoding.EncodeToString(
				[]byte(last.UpdatedAt.Format(time.RFC3339Nano) + "\n" + last.ID.String()))
		}
		if err := writeWorkspaceJSON(w, r, page); err != nil {
			logf("write history: %v", err)
		}
	}
}

func historyQuery(raw string) (modapi.WorkspaceHistoryQuery, bool) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return modapi.WorkspaceHistoryQuery{}, false
	}
	query := modapi.WorkspaceHistoryQuery{
		Status:       modapi.WorkspaceHistoryPhase(values.Get("status")),
		Direction:    modapi.WorkspaceDirectionID(strings.TrimSpace(values.Get("direction"))),
		Repositories: repositoryFilter(values["repository"]),
		Search:       strings.TrimSpace(values.Get("q")),
		Limit:        20,
	}
	switch query.Status {
	case "":
		query.Status = modapi.WorkspaceHistoryDone
	case modapi.WorkspaceHistoryDone, modapi.WorkspaceHistoryCancelled:
	default:
		return query, false
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return query, false
		}
		query.Limit = limit
	}
	if values.Has("cursor") {
		position, ok := decodeHistoryCursor(values.Get("cursor"))
		if !ok {
			return query, false
		}
		query.After = position
	}
	return query, true
}

func decodeHistoryCursor(raw string) (modapi.WorkspaceHistoryPosition, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return modapi.WorkspaceHistoryPosition{}, false
	}
	at, id, _ := strings.Cut(string(b), "\n")
	updatedAt, err := time.Parse(time.RFC3339Nano, at)
	return modapi.WorkspaceHistoryPosition{UpdatedAt: updatedAt, ID: modapi.WorkspaceTaskID(id)}, err == nil && id != ""
}
