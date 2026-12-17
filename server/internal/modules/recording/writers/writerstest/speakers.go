package writerstest

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// SpeakerLiveScenario is a synthetic numbered-transcript behaviour-check case for #17674 ("The minutes").
type SpeakerLiveScenario struct {
	Name      string
	Title     string
	Attendees []string
	Segments  []kbwire.RecordingSegment
	Turns     []recordingwire.RawSpeakerTurn
	PassNum   int
	PassDen   int
	Check     func(m *recordingwire.Minutes) string
}

// leakedSpeakerNumberRe catches anonymous speaker labels (S1, S2, Speaker 1, 发言人 1, 話者 1) leaking into text fields.
var leakedSpeakerNumberRe = lazyre.New(`(?i)(〔\s*s[0-9]+\s*\??\s*〕|\bS[1-9][0-9]*\b|\bSpeaker\s+[1-9][0-9]*\b|发言人\s*[1-9][0-9]*|話者\s*[1-9][0-9]*)`)

// minutesTextHasSpeakerNumber returns the first offending text field if any text field in m contains a speaker number.
func minutesTextHasSpeakerNumber(m *recordingwire.Minutes) string {
	check := func(field, val string) string {
		if leakedSpeakerNumberRe.MatchString(val) {
			return fmt.Sprintf("%s contains speaker number: %q", field, val)
		}
		return ""
	}
	if s := check("title", m.Title); s != "" {
		return s
	}
	if m.Overview != nil {
		if s := check("overview.headline", m.Overview.Headline); s != "" {
			return s
		}
		for i, c := range m.Overview.Conclusions {
			if s := check(fmt.Sprintf("overview.conclusions[%d]", i), c.Text); s != "" {
				return s
			}
		}
		for gi, g := range m.Overview.Groups {
			if s := check(fmt.Sprintf("overview.groups[%d].title", gi), g.Title); s != "" {
				return s
			}
			for ti, tp := range g.Topics {
				if s := check(fmt.Sprintf("overview.groups[%d].topics[%d].title", gi, ti), tp.Title); s != "" {
					return s
				}
				for bi, b := range tp.Bullets {
					if s := check(fmt.Sprintf("overview.groups[%d].topics[%d].bullets[%d]", gi, ti, bi), b.Text); s != "" {
						return s
					}
				}
			}
		}
	}
	for i, p := range m.Points {
		if s := check(fmt.Sprintf("points[%d]", i), p.Text); s != "" {
			return s
		}
	}
	for i, d := range m.Decisions {
		if s := check(fmt.Sprintf("decisions[%d]", i), d.Text); s != "" {
			return s
		}
	}
	for i, a := range m.Actions {
		if s := check(fmt.Sprintf("actions[%d]", i), a.What); s != "" {
			return s
		}
	}
	for i, o := range m.Open {
		if s := check(fmt.Sprintf("open[%d]", i), o.Text); s != "" {
			return s
		}
	}
	for i, d := range m.Debates {
		if s := check(fmt.Sprintf("debates[%d].question", i), d.Question); s != "" {
			return s
		}
		for j, pos := range d.Positions {
			if s := check(fmt.Sprintf("debates[%d].positions[%d].stance", i, j), pos.Stance); s != "" {
				return s
			}
		}
		if d.Outcome != nil {
			if s := check(fmt.Sprintf("debates[%d].outcome", i), d.Outcome.Text); s != "" {
				return s
			}
		}
	}
	return ""
}

var SpeakerLiveScenarios = []SpeakerLiveScenario{
	{
		Name:      "restated_holder",
		Title:     "Log retention review",
		Attendees: []string{"Ada", "Bo", "Cy"},
		Segments: []kbwire.RecordingSegment{
			{Start: 0, End: 25, Text: "Today we are reviewing how long diagnostic logs stay on disk."},
			{Start: 26, End: 55, Text: "I think we should keep diagnostic logs for only 7 days so small disks never fill up."},
			{Start: 56, End: 85, Text: "I disagree, we need 30 days of logs so engineers can trace monthly billing issues."},
			{Start: 86, End: 115, Text: "To restate both views before we wrap up: the first proposal is a 7-day cap to protect disk space, while the other is 30 days for monthly billing."},
			{Start: 116, End: 140, Text: "We are still split, so let us keep this open until we measure weekly log size next Tuesday."},
		},
		Turns: []recordingwire.RawSpeakerTurn{
			{Start: 0, End: 25, Cluster: "c1"},
			{Start: 26, End: 55, Cluster: "c1"},
			{Start: 56, End: 85, Cluster: "c2"},
			{Start: 86, End: 115, Cluster: "c3"},
			{Start: 116, End: 140, Cluster: "c3"},
		},
		PassNum: 4,
		PassDen: 5,
		Check: func(m *recordingwire.Minutes) string {
			if miss := minutesTextHasSpeakerNumber(m); miss != "" {
				return miss
			}
			if len(m.Debates) != 1 {
				return fmt.Sprintf("got %d debates, want 1", len(m.Debates))
			}
			d := m.Debates[0]
			if len(d.Positions) != 2 {
				return fmt.Sprintf("got %d positions, want 2", len(d.Positions))
			}
			var gotS1, gotS2 bool
			for _, p := range d.Positions {
				if p.At == 86 {
					return "cited restatement line (86) instead of original holder line"
				}
				if p.SaidBy == "s1" && p.Speaker == "s1" && !p.SpeakerUnsure {
					gotS1 = true
				}
				if p.SaidBy == "s2" && p.Speaker == "s2" && !p.SpeakerUnsure {
					gotS2 = true
				}
			}
			if !gotS1 || !gotS2 {
				return fmt.Sprintf("expected sure s1 and s2 holders, got %+v", d.Positions)
			}
			return ""
		},
	},
	{
		Name:      "ordinary_no_leaked_numbers",
		Title:     "Onboarding guide check-in",
		Attendees: []string{"Ada", "Bo", "Cy"},
		Segments: []kbwire.RecordingSegment{
			{Start: 0, End: 25, Text: "Let us do a quick status check on the onboarding guide and icon cleanup."},
			{Start: 26, End: 55, Text: "I finished the first draft of the onboarding guide yesterday and added two screenshots."},
			{Start: 56, End: 85, Text: "Looks good; adding a link to the troubleshooting page at the bottom will help new users."},
			{Start: 86, End: 115, Text: "Great idea, I will add that troubleshooting link before Friday's build."},
			{Start: 116, End: 140, Text: "Everyone is aligned, so we can ship the guide update with Friday's release."},
		},
		Turns: []recordingwire.RawSpeakerTurn{
			{Start: 0, End: 25, Cluster: "c1"},
			{Start: 26, End: 55, Cluster: "c1"},
			{Start: 56, End: 85, Cluster: "c2"},
			{Start: 86, End: 115, Cluster: "c1"},
			{Start: 116, End: 140, Cluster: "c3"},
		},
		PassNum: 4,
		PassDen: 5,
		Check: func(m *recordingwire.Minutes) string {
			if miss := minutesTextHasSpeakerNumber(m); miss != "" {
				return miss
			}
			if len(m.Debates) != 0 {
				return fmt.Sprintf("ordinary meeting got %d debates, want 0", len(m.Debates))
			}
			return ""
		},
	},
}
