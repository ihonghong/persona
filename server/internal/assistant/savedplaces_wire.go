package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/savedplaces"
)

// The saved places' side of the root package (#7891, internal/assistant/savedplaces): the component on each use, whose
// routes service.go's New binds, the Host it reaches the rest of the assistant through, and the type of the Service's
// placeBook. list_places is registered by the component's kernel module (savedplaces/module.go); save_place stays in
// the central dispatch for this pilot.

// placeBook keeps its name and its type as the Service's field (service.go): the lock under which one change of the
// saved places at a time reads, changes and writes them.
type placeBook = savedplaces.Book

// savedPlaces is the Service's saved places (internal/assistant/savedplaces). Their one state is the Service's
// placeBook, which New is handed, so each use makes them on the Service, a Service a test builds as a literal too.
func (s *Service) savedPlaces() *savedplaces.Component {
	return savedplaces.New(savedplacesHost{s, s}, &s.placeBook)
}

// toolSavePlace is the save_place tool (tools.go).
func (s *Service) toolSavePlace(ctx context.Context, args json.RawMessage) (string, error) {
	return s.savedPlaces().SaveTool(ctx, args)
}

// savedplacesHost is the saved places' Host: the Service as the platform's base and routes. The places take nothing
// else from the rest of the assistant, so the adapter holds no *Service of its own (platform_host.go says why a Host
// never embeds it).
type savedplacesHost struct {
	platform.Base
	platform.Routes
}

var _ savedplaces.Host = savedplacesHost{}
