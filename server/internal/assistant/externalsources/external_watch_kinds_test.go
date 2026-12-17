package externalsources

import (
	"fmt"
	"strings"
	"testing"
)

func TestWatchSourceKindsRejectedOnListAndPassedThroughOnCreate(t *testing.T) {
	// list accepts only an optional status filter, so a kind prefilter is refused rather than silently ignored.
	listStore := newWatchFakeStore()
	listHost := newWatchHost(t, listStore)
	if res := runWatchTool(t, listHost, `{"action":"list","kinds":["review_requested"]}`); !res.IsError ||
		!strings.Contains(fmt.Sprint(res.Content), "list accepts only an optional status filter") {
		t.Fatalf("list with kinds: %+v", res)
	}
	if got := listStore.seen(); len(got) != 0 {
		t.Fatalf("refused list reached the store: %v", got)
	}

	// create carries kinds through normalization into the stored rule (trimmed, de-duplicated, sorted).
	store := newWatchFakeStore()
	h := newWatchHost(t, store)
	h.ownerTexts = []string{"Watch this chat and tell me when anything comes in."}
	args := `{"action":"create","external_ref":{"provider":"github","container":{"kind":"repository","id":"nwverse/persona"}},"on_match":"notify","user_requested":true,"kinds":[" Review_Requested ","comment","comment"]}`
	if res := runWatchTool(t, h, args); res.IsError {
		t.Fatalf("create with kinds: %+v", res)
	}
	if len(store.created) != 1 {
		t.Fatalf("created %d watches, want 1", len(store.created))
	}
	want := []string{"Review_Requested", "comment"}
	if got := store.created[0].PreFilter.Kinds; len(got) != len(want) {
		t.Fatalf("stored kinds %v, want %v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("stored kinds %v, want %v", got, want)
			}
		}
	}
}
