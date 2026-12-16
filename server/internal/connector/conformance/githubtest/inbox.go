package githubtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Inbox is the real connector as exercised by the subscription tests.
type Inbox interface {
	connectorwire.Connector
	connectorwire.Inbox
	connectorwire.Events
}

// OpenInbox primes the Inbox through the first Watch update with the same notifications as the module tests.
func OpenInbox(t *testing.T) Inbox {
	t.Helper()
	day := Yesterday()
	list, prs, comments := Notifications(day)
	const pr = "/repos/example-org/example-repo/pulls/12"
	at := day.Add(9 * time.Hour).Format(time.RFC3339)
	prs[pr] = strings.TrimSuffix(prs[pr], "}") + `,"review_comments":1}`
	comments[pr+"/reviews"] = fmt.Sprintf(`[{"id":201,"user":{"login":"bob"},"state":"COMMENTED","submitted_at":%q}]`, at)
	comments[pr+"/comments"] = fmt.Sprintf(`[{"id":202,"user":{"login":"bob"},"body":"Synthetic inline comment","created_at":%q}]`, at)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4000")
		path := r.URL.Path
		switch {
		case path == "/user":
			_, _ = w.Write([]byte(`{"login":"me"}`))
		case path == "/notifications":
			w.Header().Set("X-Poll-Interval", "90")
			w.Header().Set("Last-Modified", "Mon, 02 Nov 2026 10:00:00 GMT")
			_, _ = w.Write([]byte(list))
		case prs[path] != "":
			_, _ = w.Write([]byte(prs[path]))
		case comments[path] != "":
			_, _ = w.Write([]byte(comments[path]))
		case strings.HasSuffix(path, "/comments") || strings.HasSuffix(path, "/reviews"):
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return open(t, srv.URL, true)
}

// Note is a notification about a single thread.
func Note(id, reason, typ, url, updated string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "reason": reason, "updated_at": updated,
		"subject":    map[string]string{"title": "Subject " + id, "url": url, "type": typ},
		"repository": map[string]string{"full_name": "example-org/example-repo", "html_url": "https://github.com/example-org/example-repo"}})
	return string(b)
}

// OpenPR is the pull request named by the review notification.
func OpenPR(reviewers string) string {
	// i18n-ignore: synthetic GitHub description
	return `{"title":"Add the example","state":"open","merged":false,"user":{"login":"alice"},"body":"示例描述\n第二行",
		"head":{"sha":"0123456789abcdef0123456789abcdef01234567"},
		"html_url":"https://github.com/example-org/example-repo/pull/12","requested_reviewers":[` + reviewers + `]}`
}

// Notifications supplies a review request, an assignment and a subscription the Inbox rules leave out.
func Notifications(day time.Time) (list string, prs, comments map[string]string) {
	const api12 = "/repos/example-org/example-repo/pulls/12"
	const api7 = "/repos/example-org/example-repo/issues/7"
	t1 := day.Add(9 * time.Hour).Format(time.RFC3339)
	prs = map[string]string{
		api12: OpenPR(`{"login":"me"}`),
		"/repos/example-org/example-repo/issues/12": `{"comments":1}`,
		// i18n-ignore: synthetic GitHub issue
		api7: `{"title":"Example bug","state":"open","user":{"login":"bob"},"body":"出错了","html_url":"https://github.com/example-org/example-repo/issues/7","comments":0}`,
	}
	comments = map[string]string{
		// i18n-ignore: synthetic GitHub comment
		"/repos/example-org/example-repo/issues/12/comments": `[{"user":{"login":"bob"},"body":"请看一下示例","created_at":"` + day.Add(8*time.Hour+59*time.Minute).Format(time.RFC3339) + `"}]`,
	}
	list = "[" + strings.Join([]string{
		Note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1),
		Note("2", "assign", "Issue", "https://api.github.com"+api7, t1),
		Note("4", "subscribed", "Issue", "https://api.github.com/repos/example-org/example-repo/issues/8", t1),
	}, ",") + "]"
	return list, prs, comments
}
