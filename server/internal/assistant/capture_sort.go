package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/captures"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Quick capture's side of the root package (#13502, #7891, internal/assistant/captures): the Service's wake of the
// loop that sorts the captures, the component on each use, the routes and the loop service.go and service_run.go
// start, and the Host with the push and its card source. A registered track as the component reads it is
// tracks_api.go's trackRow.

// captureWork is the Service's captures field: what wakes the loop that sorts the captures.
type captureWork = captures.Work

// quickCaptures is the Service's quick capture (internal/assistant/captures; the Service's field captures is its
// wake). It holds no state of its own but that wake, so each use makes it on the Service, a Service a test builds as a
// literal too.
func (s *Service) quickCaptures() *captures.Component {
	return captures.New(&capturesHost{s}, &s.captures)
}

// captureRoutes registers GET and POST /api/v1/assistant/captures (service.go calls it), bound once to a component
// that holds only its Host and the Service's wake, which nothing replaces.
func (s *Service) captureRoutes() { s.quickCaptures().Routes() }

// trackRowOf is e as quick capture reads it (tracks_api.go's trackRow), when ok.
func trackRowOf(e trackEntry, ok bool) (captures.Track, bool) {
	if !ok {
		return nil, false
	}
	return &trackRow{e}, true
}

// capturesHost is quick capture's Host: the Service it forwards to, held in a field (platform_host.go says why).
type capturesHost struct{ s *Service }

var _ captures.Host = (*capturesHost)(nil)

func (h *capturesHost) Store() Store                                { return h.s.store() }
func (h *capturesHost) Lang(ctx context.Context) i18n.Lang          { return h.s.lang(ctx) }
func (h *capturesHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h *capturesHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.call(ctx, device, method, params, out)
}
func (h *capturesHost) Device(ctx context.Context, id string) (Device, bool) {
	return h.s.device(ctx, id)
}
func (h *capturesHost) Logf(format string, args ...any)            { h.s.logf(format, args...) }
func (h *capturesHost) Handle(pattern string, fn http.HandlerFunc) { h.s.handle(pattern, fn) }
func (h *capturesHost) Models() *models.Component                  { return h.s.models() }
func (h *capturesHost) OwnMachine(ctx context.Context) string      { return h.s.settings(ctx).MachineID }
func (h *capturesHost) SpaceTracks(ctx context.Context) []string   { return h.s.spaceTracks(ctx) }
func (h *capturesHost) SpaceTrack(ctx context.Context, slug string) (captures.Track, bool) {
	return trackRowOf(h.s.spaceTrack(ctx, slug))
}
func (h *capturesHost) Track(ctx context.Context, slug string) (captures.Track, bool) {
	return trackRowOf(h.s.trackEntryOf(ctx, slug))
}
func (h *capturesHost) NormalCategories(cats []string) ([]string, bool) {
	return normalCategories(cats)
}
func (h *capturesHost) UserOnly(w http.ResponseWriter, r *http.Request) bool {
	return userOnly(w, r)
}

// TrackInboxNode asks the physical devices, as every optional capability is asked here (nodeAnnouncer).
func (h *capturesHost) TrackInboxNode(machine string) bool {
	nodes, ok := h.s.physicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, nodeproto.TrackInbox)
}

// PushCaptureSorted's push tags its card source here, where TestAllAssistantPushesTagCardSource reads it.
func (h *capturesHost) PushCaptureSorted(ctx context.Context, n Notification) {
	h.s.push(withCard(ctx, cardCaptureSorted), n)
}
