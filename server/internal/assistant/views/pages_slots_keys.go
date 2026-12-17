package views

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// pageFieldKeyPrefix starts the keys the hub gives display components drawn without one (keyPageView). Only the hub
// makes them: a page the assistant writes keeps such a key only where the page it replaces has it on a component of the
// same type, so a grant never moves to a component the owner did not choose.
const pageFieldKeyPrefix = "persona.field."

// pageFieldNameMost is how many characters of a component's own words name it in the owner's menu.
const pageFieldNameMost = 40

// pageViewItem is one component of a stored page view, decoded to fields (numbers stay json.Number), in page order.
type pageViewItem struct {
	fields map[string]any
}

// pageViewItems decodes view and lists its components, root sections first, then each detail page by name; the
// components are the view's own maps, so a change to one is in view when it is encoded again.
func pageViewItems(raw json.RawMessage) (map[string]any, []pageViewItem) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var view map[string]any
	if decoder.Decode(&view) != nil || view == nil {
		return nil, nil
	}
	var items []pageViewItem
	add := func(layout map[string]any) {
		sections, _ := layout["sections"].([]any)
		for _, s := range sections {
			section, _ := s.(map[string]any)
			list, _ := section["items"].([]any)
			for _, i := range list {
				if item, ok := i.(map[string]any); ok {
					items = append(items, pageViewItem{fields: item})
				}
			}
		}
	}
	add(view)
	pages, _ := view["pages"].(map[string]any)
	names := make([]string, 0, len(pages))
	for name := range pages {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if layout, ok := pages[name].(map[string]any); ok {
			add(layout)
		}
	}
	return view, items
}

func (item pageViewItem) key() string  { key, _ := item.fields["key"].(string); return key }
func (item pageViewItem) kind() string { kind, _ := item.fields["type"].(string); return kind }

// priorPageField is a component of the view a write replaces that carries a hub-made key.
type priorPageField struct {
	key, kind, words string
}

// priorPageFields are view's hub-made keys used once, with their component's type and own words.
func priorPageFields(raw json.RawMessage) map[string]priorPageField {
	_, items := pageViewItems(raw)
	fields := map[string]priorPageField{}
	twice := map[string]bool{}
	for _, item := range items {
		key := item.key()
		if !strings.HasPrefix(key, pageFieldKeyPrefix) {
			continue
		}
		if _, seen := fields[key]; seen {
			twice[key] = true
		}
		fields[key] = priorPageField{key: key, kind: item.kind(), words: pageFieldText(item.fields)}
	}
	for key := range twice {
		delete(fields, key)
	}
	return fields
}

// keyedPageView is what keyPageItems made of a view: the view with only valid hub-made keys left (stripped), the view
// with every display field keyed as well (keyed), and the keys it made anew (fresh, key → type).
type keyedPageView struct {
	stripped, keyed json.RawMessage
	fresh           map[string]string
}

// keyPageItems keys view against prior, the stored view it replaces (nil for a new page):
//   - A hub-made key stays where prior has it once, on a component of the same type, and view uses it once; every
//     other hub-made key is dropped, every copy of a key view uses twice included, and its component keyed anew.
//   - A display-shaped component (safeSlotFields) that came without a key takes the hub-made key of prior's component
//     of the same type and the same own words (pageFieldText) when exactly one component on each side has them and
//     the key is not already used; any other gets a new key. Components without words of their own are never matched.
//
// Own keys are the assistant's and stay. stripped and keyed are nil when they would equal view.
func keyPageItems(view, prior json.RawMessage) keyedPageView {
	var out keyedPageView
	root, items := pageViewItems(view)
	if root == nil {
		return out
	}
	kept := priorPageFields(prior)
	count := map[string]int{}
	taken := map[string]bool{}
	for _, item := range items {
		count[item.key()]++
		taken[item.key()] = true
	}
	stripped := false
	var keyless, rekey []pageViewItem
	used := map[string]bool{}
	for _, item := range items {
		key := item.key()
		switch {
		case strings.HasPrefix(key, pageFieldKeyPrefix):
			if field, ok := kept[key]; ok && field.kind == item.kind() && count[key] == 1 {
				used[key] = true
				continue
			}
			delete(item.fields, "key")
			stripped = true
			rekey = append(rekey, item)
		case key == "" && item.fields["key"] == nil:
			keyless = append(keyless, item)
		}
	}
	if stripped {
		out.stripped, _ = json.Marshal(root)
	}

	// Match components that came without a key to prior's by type and words, each side once.
	signature := func(kind, words string) string { return kind + "\x00" + words }
	priorBy := map[string][]string{}
	for key, field := range kept {
		if !used[key] && field.words != "" {
			sig := signature(field.kind, field.words)
			priorBy[sig] = append(priorBy[sig], key)
		}
	}
	newBy := map[string]int{}
	for _, item := range keyless {
		if words := pageFieldText(item.fields); words != "" {
			newBy[signature(item.kind(), words)]++
		}
	}
	keyed := false
	out.fresh = map[string]string{}
	give := func(item pageViewItem, key string) bool {
		item.fields["key"] = key
		if !safeSlotFields(item.fields) {
			delete(item.fields, "key")
			return false
		}
		taken[key], used[key], keyed = true, true, true
		return true
	}
	for _, item := range keyless {
		if words := pageFieldText(item.fields); words != "" {
			sig := signature(item.kind(), words)
			if matches := priorBy[sig]; len(matches) == 1 && newBy[sig] == 1 && !used[matches[0]] && give(item, matches[0]) {
				continue
			}
		}
		rekey = append(rekey, item)
	}
	for _, item := range rekey {
		key := pageFieldKeyPrefix + randomHex(6)
		for taken[key] {
			key = pageFieldKeyPrefix + randomHex(6)
		}
		if give(item, key) {
			out.fresh[key] = item.kind()
		}
	}
	if keyed {
		out.keyed, _ = json.Marshal(root)
	}
	return out
}

// keyPageView keys view against prior (keyPageItems) and returns the view to store, nil when it stays as it is, and
// the keys it made anew. When the keyed view would not pass the page floor (a page near 64 KB), it gets no new keys,
// and only the hub-made keys it may not keep are dropped.
func keyPageView(view, prior json.RawMessage) (json.RawMessage, map[string]string) {
	out := keyPageItems(view, prior)
	if out.keyed != nil {
		if _, err := wire.ParseStoredAgentPage(out.keyed); err == nil {
			return out.keyed, out.fresh
		}
	}
	if out.stripped != nil {
		if _, err := wire.ParseStoredAgentPage(out.stripped); err == nil {
			return out.stripped, nil
		}
	}
	return nil, nil
}

// keyNewPageView is view as a page the assistant writes stores it, keyed against prior (keyPageView), and the keys
// made anew.
func keyNewPageView(view, prior json.RawMessage) (json.RawMessage, map[string]string) {
	keyed, fresh := keyPageView(view, prior)
	if keyed == nil {
		return view, nil
	}
	return keyed, fresh
}

// FillPageKeys is the store's db.PageKeyFill for a stored page: its display components without a key get one
// (keyPageView). A grant that names nothing (no readings, no field) on a page with no display field of the
// assistant's own key is what Keep wrote on a page drawn without keys; it is rewritten to name exactly the fields just
// keyed: what the owner's Keep meant, said once, so it never widens again. The store passes grant only while the page
// shows the view the owner kept (db.FillAssistantPageKeys), so fields added after Keep are never named. A NULL grant,
// a grant that names fields, and a page with a display field of its own key (a chart page kept before charts could
// refresh) stay as they are.
func FillPageKeys(view, grant json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	ownKeyed := false
	for key := range declaredPageSlots(&db.AssistantPageRow{View: view}).Items {
		if !strings.HasPrefix(key, pageFieldKeyPrefix) {
			ownKeyed = true
		}
	}
	keyed, fresh := keyPageView(view, view)
	if keyed == nil {
		return nil, nil, nil
	}
	var rewritten json.RawMessage
	var granted pageSlots
	if !ownKeyed && len(fresh) > 0 && len(grant) > 0 && json.Unmarshal(grant, &granted) == nil && !granted.Reading && len(granted.Items) == 0 {
		rewritten = PageJSON(pageSlots{Items: fresh})
	}
	return keyed, rewritten, nil
}

// FillKeys gives page id its missing keys in the store (FillPageKeys), with the page and its routine's grant locked,
// and logs when that rewrote the routine's empty Keep grant.
func (c *Component) FillKeys(ctx context.Context, st PageStore, id string) error {
	rewrote, err := st.FillAssistantPageKeys(ctx, id, FillPageKeys)
	if rewrote {
		c.host.Logf("assistant pages: %s: the routine's empty Keep grant now names the display fields just given keys", id)
	}
	return err
}

// pageHasKeylessFields says whether page p has components in a display field's shape still without a key that
// FillPageKeys would key (the keyed page still passes the page floor): it keys them the first time the routine or the
// owner's menu reaches the page.
func pageHasKeylessFields(p *db.AssistantPageRow) bool {
	_, fresh := keyPageView(p.View, p.View)
	return len(fresh) > 0
}

// pageFieldName is how the owner's menu names display field key of page: by the component's own words (a text, a
// label, a chart's title, a table's caption, the first stat's label), or else as the nth field of its type.
type pageFieldName struct {
	words string
	kind  string
	nth   int
}

// pageFieldNames names page's display fields (declaredPageSlots), in page order; fields of one type with the same
// words are named by their place.
func pageFieldNames(page *db.AssistantPageRow) ([]string, map[string]pageFieldName) {
	declared := declaredPageSlots(page)
	_, items := pageViewItems(page.View)
	var order []string
	names := map[string]pageFieldName{}
	counts := map[string]int{}
	for _, item := range items {
		key, kind := item.key(), item.kind()
		if declared.Items[key] != kind || kind == "" {
			continue
		}
		if _, seen := names[key]; seen {
			continue
		}
		counts[kind]++
		order = append(order, key)
		names[key] = pageFieldName{words: pageFieldWords(item.fields), kind: kind, nth: counts[kind]}
	}
	// Two fields of a type with the same words are told apart by their place among that type.
	same := map[string]int{}
	for _, name := range names {
		same[name.kind+"\x00"+name.words]++
	}
	for key, name := range names {
		if same[name.kind+"\x00"+name.words] > 1 {
			name.words = ""
			names[key] = name
		}
	}
	return order, names
}

// pageFieldWords are a component's own words for its name in the menu, at most pageFieldNameMost characters.
func pageFieldWords(item map[string]any) string {
	words := pageFieldText(item)
	if utf8.RuneCountInString(words) > pageFieldNameMost {
		words = string([]rune(words)[:pageFieldNameMost-1]) + "…"
	}
	return words
}

// pageFieldText is a component's own words, on one line: a text's text, a metric's or progress bar's label, a chart's
// title, a table's caption, a stat grid's first label; "" for any other.
func pageFieldText(item map[string]any) string {
	text := func(field string) string { s, _ := item[field].(string); return s }
	var words string
	switch item["type"] {
	case "text":
		words = text("text")
	case "metric", "progress":
		words = text("label")
	case "chart":
		words = text("title")
	case "table":
		words = text("caption")
	case "stat_grid":
		if stats, _ := item["stats"].([]any); len(stats) > 0 {
			if first, ok := stats[0].(map[string]any); ok {
				words, _ = first["label"].(string)
			}
		}
	}
	return strings.Join(strings.Fields(words), " ")
}

// title is the menu button that allows only this field, in the owner's language.
func (name pageFieldName) title(l i18n.Lang) string {
	kind := watchWord(l, "slot_kind_"+name.kind)
	if name.words == "" {
		return i18n.T(l, "assistant-page-watch.only_slot_nth", i18n.Args{"type": kind, "n": name.nth})
	}
	return i18n.T(l, "assistant-page-watch.only_slot", i18n.Args{"name": name.words, "type": kind})
}
