package models

import (
	"cmp"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// switchSourceGroup is where provider runs: a launcher on your computers, a launcher or channel added in Persona
// (managed), or a direct API or extension connection. Plugins have their own models and are not a source.
func switchSourceGroup(p ModelProvider) (assistantwire.ModelSwitchSourceGroup, bool) {
	switch {
	case p.Hidden || p.Kind == "plugin" || p.ID == "":
		return "", false
	case p.Kind == "api":
		return assistantwire.ModelSwitchSourceGroupAPI, true
	case p.Kind == "launcher" && p.Source == "persona":
		return assistantwire.ModelSwitchSourceGroupManaged, true
	case p.Kind == "launcher":
		return assistantwire.ModelSwitchSourceGroupLauncher, true
	}
	return "", false
}

func switchSourceGroupOrder(g assistantwire.ModelSwitchSourceGroup) int {
	return slices.Index(assistantwire.ModelSwitchSourceGroups, g)
}

// switchSource is p as the source picker shows it. Health comes from the provider's own status only: a source with
// a status message is down, one without is ok once it is usable (a launcher on a computer, a connection with a key),
// else unknown. Nothing is probed.
func (c *Component) switchSource(p ModelProvider, group assistantwire.ModelSwitchSourceGroup) assistantwire.ModelSwitchSource {
	out := assistantwire.ModelSwitchSource{
		Provider: p.ID, Name: cmp.Or(p.Name, p.ID), Group: group, Agent: p.Agent, Machines: slices.Clone(p.Machines),
		Health: assistantwire.ModelSwitchSourceHealthUnknown, DefaultModel: p.Model, Models: []assistantwire.ModelSwitchSourceModel{},
	}
	switch {
	case p.Status != "":
		out.Health, out.HealthNote = assistantwire.ModelSwitchSourceHealthDown, p.Status
	case p.Kind == "launcher" && (len(p.Machines) != 0 || p.Source == "builtin"), p.HasKey:
		out.Health = assistantwire.ModelSwitchSourceHealthOk
	}
	for _, m := range p.Models {
		row := assistantwire.ModelSwitchSourceModel{ID: assistantwire.ModelSwitchModelID(m.ID), Name: m.Name, DefaultEffort: m.DefaultEffort}
		if !m.NoEffort {
			row.Efforts = slices.Clone(m.Efforts)
		}
		out.Models = append(out.Models, row)
	}
	return out
}

func (c *Component) serveSwitchSources(w http.ResponseWriter, r *http.Request) {
	ctx := c.host.WithRequestDeviceMemo(r.Context())
	out := assistantwire.ModelSwitchSources{Sources: []assistantwire.ModelSwitchSource{}, Balanced: true, BackgroundOptIn: true}
	for _, p := range c.ModelProviders(ctx) {
		if group, ok := switchSourceGroup(p); ok {
			out.Sources = append(out.Sources, c.switchSource(p, group))
		}
	}
	slices.SortStableFunc(out.Sources, func(a, b assistantwire.ModelSwitchSource) int {
		return cmp.Compare(switchSourceGroupOrder(a.Group), switchSourceGroupOrder(b.Group))
	})
	apierr.WriteJSON(w, out)
}
