package node

// Read-only disk transcript reader for stopped omp sessions. The JSONL-to-proto-item mapping and the mtime/size cache
// live in server/internal/agentexec/light (transcript.go); this file keeps the node's cache field and the
// session.items paging contract shared with the Cursor disk reader (diskItemsPage).

import (
	"encoding/json"
	"fmt"

	light "github.com/nwverse/persona/server/internal/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const ompTranscriptMaxBytes = light.TranscriptMaxBytes

// ompTranscriptCache is the node's parsed-transcript cache (node.go holds one on Node).
type ompTranscriptCache = light.TranscriptCache

const ompTranscriptCacheMax = light.TranscriptCacheMax

func (n *Node) ompTranscriptCache() *ompTranscriptCache {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ompTranscripts == nil {
		n.ompTranscripts = light.NewTranscriptCache()
	}
	return n.ompTranscripts
}

// ompItemsParams is the subset of session.items parameters the stopped-omp reader honors.
type ompItemsParams struct {
	AfterSeq  *int `json:"after_seq"`
	BeforeSeq int  `json:"before_seq"`
	Limit     int  `json:"limit"`
}

func (n *Node) ompDiskItemsPage(id string, raw json.RawMessage) (map[string]any, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, lines, _, err := n.ompTranscriptCache().Read(s.Path)
	if err != nil {
		return nil, err
	}
	return diskItemsPage(items, lines, "omp-disk:"+id, raw), nil
}

// diskItemsPage pages the items a node-read disk transcript holds (a stopped omp's, a Cursor CLI chat's) with the
// session.items contract of the node's transcript files and the runtime SDK's page helper: after_seq pages forward
// (more_after), otherwise the newest limit items counted back (has_more). lines is the last source line read, the
// to_seq of an empty page; history names the projection a cached page belongs to.
func diskItemsPage(items []proto.Item, lines int, history string, raw json.RawMessage) map[string]any {
	var p ompItemsParams
	_ = json.Unmarshal(raw, &p)
	if p.AfterSeq != nil {
		after := *p.AfterSeq
		var rest []proto.Item
		for _, it := range items {
			if it.Seq > after {
				rest = append(rest, it)
			}
		}
		page := rest
		cut := false
		if len(page) > 500 {
			k := 500
			for k < len(page) && page[k].Seq == page[k-1].Seq {
				k++ // never split one source line's items across pages
			}
			page = page[:k]
			cut = true
		}
		toSeq := lines
		if len(page) > 0 {
			toSeq = page[len(page)-1].Seq
		}
		return map[string]any{
			"items": page, "has_more": false, "more_after": cut,
			"history": history, "from_seq": after, "to_seq": toSeq,
		}
	}
	before := p.BeforeSeq
	var base []proto.Item
	for _, it := range items {
		if before <= 0 || it.Seq < before {
			base = append(base, it)
		}
	}
	limit := p.Limit
	if limit <= 0 || limit > 500 {
		limit = 80
	}
	start := max(0, len(base)-limit)
	for start > 0 && base[start].Seq == base[start-1].Seq {
		start--
	}
	page := base[start:]
	toSeq := lines
	if len(page) > 0 {
		toSeq = page[len(page)-1].Seq
	}
	return map[string]any{
		"items": page, "has_more": start > 0, "history": history, "to_seq": toSeq,
	}
}

// ompDiskItem returns one positional item ("<line>#<index>") whole.
func (n *Node) ompDiskItem(id, itemID string) (proto.Item, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return proto.Item{}, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, _, _, err := n.ompTranscriptCache().Read(s.Path)
	if err != nil {
		return proto.Item{}, err
	}
	for _, it := range items {
		if it.ID == itemID {
			return it, nil
		}
	}
	return proto.Item{}, fmt.Errorf("no item %s", itemID)
}
