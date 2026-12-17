package externalsources

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	watchUUIDRe = lazyre.New(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	watchNumRe  = lazyre.New(`^[0-9]{6,}$`)
)

var opaqueWatchIDPrefixes = []string{
	"oc_", "omt_", "ou_", "om_", "on_",
	"acc_", "sub_", "src_", "watch_", "bnd_",
	"ix_", "todo_", "dir_", "msg_", "ext_",
	"feed_", "chat_", "ch_", "usr_", "cli_",
}

// WatchStore is the store of the watch rules: the watch_source tool, the watch routes, and the Inbox's
// delivery of a watch's matches read and write them through it.
type WatchStore interface {
	CreateExternalWatch(context.Context, assistantwire.ExternalWatchID, assistantwire.ExternalWatchInput, time.Time) (assistantwire.ExternalWatch, error)
	ExternalWatch(context.Context, assistantwire.ExternalWatchID) (assistantwire.ExternalWatch, bool, error)
	ListExternalWatches(context.Context, string, assistantwire.ExternalWatchStatus) ([]assistantwire.ExternalWatch, error)
	ListAllExternalWatches(context.Context, assistantwire.ExternalWatchStatus) ([]assistantwire.ExternalWatch, error)
	SetExternalWatchStatus(context.Context, assistantwire.ExternalWatchID, assistantwire.ExternalWatchStatus, time.Time) (assistantwire.ExternalWatch, error)
	DeleteExternalWatch(context.Context, assistantwire.ExternalWatchID) error
}

type externalWatchRoutes struct{ service *Component }

// WatchRoutes is the watch routes, as the kernel's module.
func (c *Component) WatchRoutes() seam.Module { return externalWatchRoutes{service: c} }

func (externalWatchRoutes) Name() seam.ModuleName { return seam.NewModuleName("external-watches") }

func (x externalWatchRoutes) Register(k seam.Kernel) {
	route := func(pattern string, serve func(http.ResponseWriter, *http.Request, WatchStore)) {
		k.Route(seam.NewRoute(pattern, func(rw http.ResponseWriter, r *http.Request) {
			if !k.Full(r) {
				writeExternalSourceError(rw, http.StatusForbidden, "forbidden")
				return
			}
			store, ok := x.service.host.Store().(WatchStore)
			if !ok {
				writeExternalSourceError(rw, http.StatusServiceUnavailable, "external_watches_unavailable")
				return
			}
			serve(rw, r, store)
		}))
	}
	route(assistantwire.ExternalWatchesListRoute, x.list)
	route(assistantwire.ExternalWatchesPauseRoute, x.pause)
	route(assistantwire.ExternalWatchesResumeRoute, x.resume)
	route(assistantwire.ExternalWatchesDeleteRoute, x.delete)
}

func (x externalWatchRoutes) list(rw http.ResponseWriter, r *http.Request, store WatchStore) {
	q := r.URL.Query()
	var filterStatus assistantwire.ExternalWatchStatus
	if raw := strings.TrimSpace(q.Get("status")); raw != "" {
		parsed, err := externalbindingadapt.WatchStatus(assistantwire.ExternalWatchStatus(raw))
		if err != nil {
			writeExternalSourceError(rw, http.StatusBadRequest, "invalid_watch_status")
			return
		}
		filterStatus = parsed
	}
	ctx := r.Context()
	var all []assistantwire.ExternalWatch
	var err error
	if q.Has("space") {
		all, err = store.ListExternalWatches(ctx, q.Get("space"), "")
	} else {
		all, err = store.ListAllExternalWatches(ctx, "")
	}
	if err != nil {
		x.service.host.Logf("external watches list: %v", err)
		writeExternalSourceError(rw, http.StatusServiceUnavailable, "external_watches_unavailable")
		return
	}
	l := x.service.host.RequestLang(r)
	var counts assistantwire.ExternalWatchCounts
	views := make([]assistantwire.ExternalWatchView, 0, len(all))
	for _, watch := range all {
		counts.Total++
		switch watch.Status {
		case assistantwire.ExternalWatchActive:
			counts.Active++
		case assistantwire.ExternalWatchPaused:
			counts.Paused++
		case assistantwire.ExternalWatchCompleted:
			counts.Completed++
		}
		if filterStatus != "" && watch.Status != filterStatus {
			continue
		}
		views = append(views, x.service.externalWatchView(ctx, l, watch))
	}
	rw.Header().Set("Cache-Control", "private, no-store")
	apierr.WriteJSON(rw, assistantwire.ExternalWatchListResponse{Watches: views, Counts: counts})
}

func (x externalWatchRoutes) pause(rw http.ResponseWriter, r *http.Request, store WatchStore) {
	id := assistantwire.ExternalWatchID(strings.TrimSpace(r.PathValue("id")))
	if id == "" {
		writeExternalSourceError(rw, http.StatusBadRequest, "invalid_watch_id")
		return
	}
	ctx := r.Context()
	existing, found, err := store.ExternalWatch(ctx, id)
	if err != nil {
		x.service.host.Logf("external watches read %s: %v", id, err)
		writeExternalSourceError(rw, http.StatusServiceUnavailable, "external_watches_unavailable")
		return
	}
	if !found {
		writeExternalSourceError(rw, http.StatusNotFound, "watch_not_found")
		return
	}
	if existing.Status == assistantwire.ExternalWatchCompleted {
		writeExternalSourceError(rw, http.StatusConflict, "watch_already_completed")
		return
	}
	saved := existing
	if existing.Status != assistantwire.ExternalWatchPaused {
		saved, err = store.SetExternalWatchStatus(ctx, id, assistantwire.ExternalWatchPaused, time.Now().UTC())
		if err != nil {
			x.writeStoreError(rw, err)
			return
		}
		x.service.host.WatchesChanged(ctx)
	}
	rw.Header().Set("Cache-Control", "private, no-store")
	apierr.WriteJSON(rw, assistantwire.ExternalWatchResponse{Watch: x.service.externalWatchView(ctx, x.service.host.RequestLang(r), saved)})
}

func (x externalWatchRoutes) resume(rw http.ResponseWriter, r *http.Request, store WatchStore) {
	id := assistantwire.ExternalWatchID(strings.TrimSpace(r.PathValue("id")))
	if id == "" {
		writeExternalSourceError(rw, http.StatusBadRequest, "invalid_watch_id")
		return
	}
	ctx := r.Context()
	existing, found, err := store.ExternalWatch(ctx, id)
	if err != nil {
		x.service.host.Logf("external watches read %s: %v", id, err)
		writeExternalSourceError(rw, http.StatusServiceUnavailable, "external_watches_unavailable")
		return
	}
	if !found {
		writeExternalSourceError(rw, http.StatusNotFound, "watch_not_found")
		return
	}
	saved := existing
	if existing.Status != assistantwire.ExternalWatchActive {
		saved, err = store.SetExternalWatchStatus(ctx, id, assistantwire.ExternalWatchActive, time.Now().UTC())
		if err != nil {
			x.writeStoreError(rw, err)
			return
		}
		x.service.host.WatchesChanged(ctx)
	}
	rw.Header().Set("Cache-Control", "private, no-store")
	apierr.WriteJSON(rw, assistantwire.ExternalWatchResponse{Watch: x.service.externalWatchView(ctx, x.service.host.RequestLang(r), saved)})
}

func (x externalWatchRoutes) delete(rw http.ResponseWriter, r *http.Request, store WatchStore) {
	id := assistantwire.ExternalWatchID(strings.TrimSpace(r.PathValue("id")))
	if id == "" {
		writeExternalSourceError(rw, http.StatusBadRequest, "invalid_watch_id")
		return
	}
	ctx := r.Context()
	if err := store.DeleteExternalWatch(ctx, id); err != nil {
		x.writeStoreError(rw, err)
		return
	}
	x.service.host.WatchesChanged(ctx)
	rw.WriteHeader(http.StatusNoContent)
}

func (x externalWatchRoutes) writeStoreError(rw http.ResponseWriter, err error) {
	if errors.Is(err, externalsourcestore.ErrWatchNotFound) {
		writeExternalSourceError(rw, http.StatusNotFound, "watch_not_found")
		return
	}
	x.service.host.Logf("external watches: %v", err)
	writeExternalSourceError(rw, http.StatusServiceUnavailable, "external_watches_unavailable")
}

func (c *Component) externalWatchView(ctx context.Context, l i18n.Lang, watch assistantwire.ExternalWatch) assistantwire.ExternalWatchView {
	sourceLabel, sourceDetail := externalWatchPlainSource(l, watch.ExternalRef)
	title := strings.TrimSpace(watch.Title)
	if title == "" {
		title = sourceLabel
	}
	senders := slices.Clone(watch.PreFilter.Senders)
	keywords := slices.Clone(watch.PreFilter.Keywords)
	mentions := formatWatchMentions(l, watch.PreFilter.Mentions)
	kinds := slices.Clone(watch.PreFilter.Kinds)
	return assistantwire.ExternalWatchView{
		ID:              watch.ID,
		Title:           title,
		Source:          watch.ExternalRef.Provider,
		SourceLabel:     sourceLabel,
		SourceDetail:    sourceDetail,
		Senders:         senders,
		Keywords:        keywords,
		Mentions:        mentions,
		Kinds:           kinds,
		MatchSummary:    externalWatchMatchSummary(l, sourceLabel, kinds, senders, keywords, mentions),
		OnMatch:         watch.OnMatch,
		OnMatchLabel:    externalWatchActionLabel(l, watch.OnMatch),
		Instruction:     strings.TrimSpace(watch.Instruction),
		AckText:         watch.AckText,
		OneShot:         watch.OneShot,
		LifecycleLabel:  externalWatchLifecycleLabel(l, watch.OneShot),
		Status:          watch.Status,
		StatusLabel:     externalWatchStatusLabel(l, watch.Status),
		TriggerCount:    watch.TriggerCount,
		LastTriggeredAt: watch.LastTriggeredAt,
		CreatedAt:       watch.CreatedAt,
		UpdatedAt:       watch.UpdatedAt,
		Space:           watch.Space,
		SpaceLabel:      c.externalWatchSpaceLabel(ctx, l, watch.Space),
	}
}

func (c *Component) externalWatchSpaceLabel(ctx context.Context, l i18n.Lang, space string) string {
	space = strings.TrimSpace(space)
	if space == "" {
		return ""
	}
	if space == identity.SpaceHealth {
		return i18n.T(l, "assistant-external_watches.space_health")
	}
	if title, ok := c.host.TrackTitle(ctx, space); ok && strings.TrimSpace(title) != "" {
		return strings.TrimSpace(title)
	}
	return humanizeWatchSlug(space)
}

func externalWatchPlainSource(l i18n.Lang, ref assistantwire.ExternalRef) (label, detail string) {
	const prefix = "assistant-external_watches."
	var base string
	var details []string
	switch ref.Provider {
	case "mail":
		base = i18n.T(l, prefix+"source_mail")
		if ch := friendlyWatchPart(string(ref.Channel)); ch != "" {
			details = append(details, ch)
		}
		if cid := strings.TrimSpace(string(ref.Container.ID)); cid != "" {
			if strings.EqualFold(cid, "INBOX") {
				details = append(details, i18n.T(l, prefix+"source_mail_inbox"))
			} else if friendly := friendlyWatchPart(cid); friendly != "" {
				details = append(details, friendly)
			}
		}
	case "lark":
		switch {
		case ref.Item.Kind == "thread":
			base = i18n.T(l, prefix+"source_lark_thread")
			if friendly := friendlyWatchPart(string(ref.Container.ID)); friendly != "" {
				details = append(details, friendly)
			}
		case ref.Container.Kind == "chat":
			if friendly := friendlyWatchPart(string(ref.Container.ID)); friendly != "" {
				base = i18n.T(l, prefix+"source_lark")
				details = append(details, friendly)
			} else {
				base = i18n.T(l, prefix+"source_lark_chat")
			}
		default:
			base = i18n.T(l, prefix+"source_lark")
			if friendly := friendlyWatchPart(string(ref.Container.ID)); friendly != "" {
				details = append(details, friendly)
			}
		}
	case "github":
		base = i18n.T(l, prefix+"source_github")
		if ref.Container.Kind == assistantwire.ExternalKindRepository && strings.TrimSpace(string(ref.Container.ID)) != "" {
			details = append(details, textfmt.Clip(textfmt.OneLine(string(ref.Container.ID)), 64))
		}
		switch ref.Item.Kind {
		case assistantwire.ExternalKindPull:
			if id := strings.TrimSpace(string(ref.Item.ID)); id != "" {
				details = append(details, i18n.T(l, prefix+"source_github_pr", i18n.Args{"number": id}))
			}
		case assistantwire.ExternalKindIssue:
			if id := strings.TrimSpace(string(ref.Item.ID)); id != "" {
				details = append(details, i18n.T(l, prefix+"source_github_issue", i18n.Args{"number": id}))
			}
		}
	case "subscription":
		base = i18n.T(l, prefix+"source_subscription")
		if cid := strings.TrimSpace(string(ref.Container.ID)); cid != "" {
			if host := friendlyWatchURLHost(cid); host != "" {
				details = append(details, host)
			} else if friendly := friendlyWatchPart(cid); friendly != "" {
				details = append(details, friendly)
			}
		}
	default:
		base = humanizeWatchSlug(string(ref.Provider))
		if friendly := friendlyWatchPart(string(ref.Container.ID)); friendly != "" {
			details = append(details, friendly)
		}
	}
	detail = strings.Join(details, " · ")
	if detail != "" {
		return base + " · " + detail, detail
	}
	return base, ""
}

func externalWatchMatchSummary(l i18n.Lang, sourceLabel string, kinds, senders, keywords, mentions []string) string {
	const prefix = "assistant-external_watches."
	parts := []string{sourceLabel}
	hasFilter := false
	if len(kinds) > 0 {
		hasFilter = true
		parts = append(parts, i18n.T(l, prefix+"match_kinds", i18n.Args{"value": strings.Join(kinds, ", ")}))
	}
	if len(senders) > 0 {
		hasFilter = true
		parts = append(parts, i18n.T(l, prefix+"match_from", i18n.Args{"value": strings.Join(senders, ", ")}))
	}
	if len(keywords) > 0 {
		hasFilter = true
		parts = append(parts, i18n.T(l, prefix+"match_keywords", i18n.Args{"value": strings.Join(keywords, ", ")}))
	}
	if len(mentions) > 0 {
		hasFilter = true
		parts = append(parts, i18n.T(l, prefix+"match_mentions", i18n.Args{"value": strings.Join(mentions, ", ")}))
	}
	if !hasFilter {
		parts = append(parts, i18n.T(l, prefix+"match_any"))
	}
	return strings.Join(parts, " · ")
}

func externalWatchActionLabel(l i18n.Lang, action assistantwire.ExternalWatchAction) string {
	if action == assistantwire.ExternalWatchActionWake {
		return i18n.T(l, "assistant-external_watches.action_wake")
	}
	return i18n.T(l, "assistant-external_watches.action_notify")
}

func externalWatchLifecycleLabel(l i18n.Lang, oneShot bool) string {
	if oneShot {
		return i18n.T(l, "assistant-external_watches.lifecycle_once")
	}
	return i18n.T(l, "assistant-external_watches.lifecycle_standing")
}

func externalWatchStatusLabel(l i18n.Lang, status assistantwire.ExternalWatchStatus) string {
	switch status {
	case assistantwire.ExternalWatchPaused:
		return i18n.T(l, "assistant-external_watches.status_paused")
	case assistantwire.ExternalWatchCompleted:
		return i18n.T(l, "assistant-external_watches.status_completed")
	default:
		return i18n.T(l, "assistant-external_watches.status_active")
	}
}

func formatWatchMentions(l i18n.Lang, mentions []string) []string {
	if len(mentions) == 0 {
		return nil
	}
	out := make([]string, 0, len(mentions))
	for _, raw := range mentions {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || isOpaqueWatchID(trimmed) {
			continue
		}
		if label, ok := inboxview.WatchMentionDirectMessagesLabel(l, trimmed); ok {
			out = append(out, label)
			continue
		}
		out = append(out, "@"+strings.TrimPrefix(trimmed, "@"))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func friendlyWatchURLHost(raw string) string {
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return textfmt.Clip(textfmt.OneLine(u.Hostname()), 64)
}

func friendlyWatchPart(raw string) string {
	s := strings.TrimSpace(textfmt.OneLine(raw))
	if s == "" || isOpaqueWatchID(s) {
		return ""
	}
	return textfmt.Clip(s, 64)
}

func isOpaqueWatchID(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return true
	}
	lower := strings.ToLower(s)
	for _, p := range opaqueWatchIDPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	if watchUUIDRe.MatchString(s) || watchNumRe.MatchString(s) {
		return true
	}
	// Email addresses and domain names remain human-readable.
	if strings.ContainsAny(s, "@ ") {
		return false
	}
	if len(s) >= 16 {
		hasDigit := false
		allToken := true
		for _, r := range s {
			if unicode.IsDigit(r) {
				hasDigit = true
			} else if !unicode.IsLetter(r) && r != '_' && r != '-' {
				allToken = false
				break
			}
		}
		if allToken && hasDigit {
			return true
		}
	}
	return false
}

func humanizeWatchSlug(slug string) string {
	s := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(slug, "_", " "), "-", " "))
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}
