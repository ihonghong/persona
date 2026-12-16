package knowledge

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func BodyInfo(x kb.Entry) string {
	switch x.Kind {
	case kb.KindDoc, kb.KindMeeting, kb.KindEvent:
	default:
		return ""
	}
	it := kb.Item{Kind: x.Kind, BodyState: x.BodyState, BodyBytes: x.BodyBytes, BodyFetchedAt: x.BodyFetchedAt, BodySourceUpdatedAt: x.BodySourceUpdatedAt, ModifiedAt: x.ModifiedAt}
	return renderBodyInfo(it, true)
}

func bodyInfo(it kb.Item) string {
	return renderBodyInfo(it, false)
}

func renderBodyInfo(it kb.Item, list bool) string {
	if it.BodyState == "" && it.Content != "" {
		it.BodyState = "complete"
	}
	if it.BodyBytes == 0 {
		it.BodyBytes = len(it.Content)
	}
	if it.BodySourceUpdatedAt.IsZero() {
		it.BodySourceUpdatedAt = it.ModifiedAt
	}
	stale := it.Stale()
	if list {
		// Preserve the stale signal and leave the exact timestamps to kb_get.
		it.BodyFetchedAt, it.BodySourceUpdatedAt = time.Time{}, time.Time{}
	}
	raw, _ := json.Marshal(struct {
		State    string    `json:"body_state"`
		Bytes    int       `json:"body_bytes"`
		Stale    bool      `json:"stale"`
		Metadata bool      `json:"metadata_only"`
		Fetched  time.Time `json:"body_fetched_at,omitzero"`
		Updated  time.Time `json:"body_source_updated_at,omitzero"`
	}{it.BodyState, it.BodyBytes, stale, it.MetadataOnly(), it.BodyFetchedAt, it.BodySourceUpdatedAt})
	return string(raw)
}

func detailBody(e *kb.Engine, kind string, d *kb.Detail, restricted bool) string {
	switch kind {
	case kb.KindRecording:
		return RecordingInfo(e, d, restricted)
	case kb.KindDoc, kb.KindMeeting, kb.KindEvent:
		var it kb.Item
		if json.Unmarshal(d.Meta, &it) == nil {
			it.Kind = kind
			return bodyInfo(it)
		}
	}
	return ""
}

// Restricted readers must not recover calendar or imported meeting references
// from raw metadata or link lists after the coverage header has omitted them.
func restrictedRecording(d *kb.Detail) *kb.Detail {
	copy := *d
	var meta map[string]json.RawMessage
	if json.Unmarshal(d.Meta, &meta) != nil {
		meta = nil
	}
	for _, key := range []string{"meeting", "imported_meeting", "items", "excluded"} {
		delete(meta, key)
	}
	copy.Meta, _ = json.Marshal(meta)
	copy.Links = nil
	copy.Removed = nil
	return &copy
}

// RecordingFormatter shares a lazy URL index across all recordings in one response.
func RecordingFormatter(e *kb.Engine, restricted bool) func(*kb.Detail) string {
	index := sync.OnceValue(func() map[string]map[string]string {
		out := map[string]map[string]string{}
		for _, it := range e.Store.Items(kb.KindDoc) {
			if it.URL == "" || DocSensitive(it.Sensitive, it.Category) {
				continue
			}
			url := recordingwire.CanonicalArtifactURL(it.URL)
			if url == "" {
				continue
			}
			if out[url] == nil {
				out[url] = map[string]string{}
			}
			out[url][it.ID] = it.BodyState
		}
		return out
	})
	return func(d *kb.Detail) string {
		var r kb.Recording
		var m kb.Minutes
		var recap kb.DayRecap
		_ = json.Unmarshal(d.Meta, &r)
		var view struct {
			Transcription *recordingwire.MeetingTranscription `json:"transcription"`
		}
		if json.Unmarshal(d.Meta, &view) == nil && view.Transcription != nil {
			r.Conv = &recordingwire.Meeting{Transcription: view.Transcription}
		}
		_ = json.Unmarshal(d.Minutes, &m)
		_ = json.Unmarshal(d.Recap, &recap)
		info := recordingCoverage(&r, &m, &recap, d.Paused, len(d.Segments) > 0 || d.Recent != "")
		if !restricted {
			for key, ref := range map[string]*recordingwire.MeetingRef{"meeting": r.Meeting, "imported_meeting": r.ImportedMeeting} {
				if ref == nil || (string(ref.Kind) != kb.KindMeeting && string(ref.Kind) != kb.KindEvent) {
					continue
				}
				if it, ok := e.Store.Item(string(ref.Kind), string(ref.ID)); ok {
					info[key] = map[string]string{"id": it.ID, "body_state": it.BodyState}
				}
			}
		}
		docs := map[string]string{}
		for _, link := range d.Links {
			if link.Kind == kb.KindDoc && !DocSensitive(link.Sensitive, link.Category) {
				docs[link.ID] = link.BodyState
			}
		}
		for _, ref := range m.References {
			if url := recordingwire.CanonicalArtifactURL(ref.URL); url != "" {
				for id, state := range index()[url] {
					docs[id] = state
				}
			}
		}
		if len(docs) > 0 {
			info["documents"] = docs
		}
		raw, _ := json.Marshal(info)
		return string(raw)
	}
}

func RecordingInfo(e *kb.Engine, d *kb.Detail, restricted bool) string {
	return RecordingFormatter(e, restricted)(d)
}

// RecordingListInfo does not open transcripts or enumerate linked documents.
func RecordingListInfo(e *kb.Engine, r *kb.Recording, paused string) string {
	var m kb.Minutes
	var recap kb.DayRecap
	if r.MinutesState == recordingwire.MinutesReady {
		if v, err := e.Store.ReadMinutes(string(r.ID)); err == nil && v != nil {
			m = *v
		}
	}
	if r.RecapState == recordingwire.MinutesReady {
		if v, err := e.ReadDayRecap(string(r.ID)); err == nil && v != nil {
			recap = *v
		}
	}
	info := recordingCoverage(r, &m, &recap, paused, false)
	// Keep short coverage objects intact. Replace long gap arrays with
	// counts before encoding. The intervals remain available in kb_get.
	if gaps, ok := info["gaps"].([]recordingwire.CoverageGap); ok && len(gaps) > 0 {
		delete(info, "gaps")
		info["gap_count"] = len(gaps)
	}
	if gaps, ok := info["transcription_gaps"].([][2]float64); ok {
		delete(info, "transcription_gaps")
		info["transcription_gap_count"] = len(gaps)
	}
	raw, _ := json.Marshal(info)
	if len(raw) > 200 {
		delete(info, "minutes_state")
		if len(paused) > 24 {
			info["paused"] = "…"
		}
		raw, _ = json.Marshal(info)
	}
	return string(raw)
}

func recordingCoverage(r *kb.Recording, m *kb.Minutes, recap *kb.DayRecap, paused string, hasText bool) map[string]any {
	state := "no_minutes"
	switch {
	case r.MinutesState == recordingwire.MinutesFailed:
	case r.MinutesState == recordingwire.MinutesPending:
		state = "pending_sync"
	case strings.TrimSpace(m.Markdown) != "":
		state = "complete"
		if m.Partial || m.MaterialsTruncated {
			state = "truncated"
		}
	}
	gaps := recap.Gaps
	if len(gaps) == 0 && r.Coverage != nil {
		gaps = r.Coverage.Gaps
	}
	recState := "pending_sync"
	if r.Complete && (r.Segments > 0 || hasText) {
		recState = "complete"
	}
	if r.Trimmed() {
		recState = "not_found"
	} else if len(gaps) > 0 {
		recState = "truncated"
	}
	info := map[string]any{"body_state": recState, "paused": paused, "partial": m.Partial || recap.Partial, "materials_truncated": m.MaterialsTruncated, "gaps": gaps, "minutes": map[string]string{"body_state": state}, "minutes_state": r.MinutesState}
	if tr := recordingwire.HubTranscription(r); tr != nil && len(tr.Gaps) > 0 {
		info["transcription_gaps"] = tr.Gaps
		if !r.Trimmed() {
			info["body_state"] = "truncated"
		}
	}
	return info
}
