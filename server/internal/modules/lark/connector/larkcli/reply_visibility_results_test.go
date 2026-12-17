package larkcli

import (
	"encoding/json"
	"strings"
	"testing"

	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func TestReplyVisibilitySearchMessagesFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  string
		raw     string
		blocked []string
	}{
		{
			name:   "explicit chat and unknown owners",
			config: `{"inbox_exclude_chats":["oc_excluded_group"]}`,
			raw: `{"messages":[` +
				`{"message_id":"om_visible","chat_id":"oc_visible_group","chat_name":"Visible Group","chat_type":"private","chat_mode":"group","content":{"text":"VISIBLE-BODY"}},` +
				`{"message_id":"om_excluded_metadata","chat_id":"oc_excluded_group","chat_name":"EXCLUDED-TITLE","chat_type":"group","sender":{"name":"EXCLUDED-SENDER"},"message_app_link":"https://example.invalid/EXCLUDED-LINK","content":{"text":"EXCLUDED-BODY"}},` +
				`{"message_id":"om_missing_owner","chat_name":"MISSING-OWNER-TITLE","chat_type":"group","content":{"text":"MISSING-OWNER-BODY"}},` +
				`{"message_id":"om_blank_owner","chat_id":"  ","chat_name":"BLANK-OWNER-TITLE","chat_type":"group","content":{"text":"BLANK-OWNER-BODY"}}` +
				`],"total":99,"has_more":true,"page_token":"next-page"}`,
			blocked: []string{"oc_excluded_group", "om_excluded_metadata", "EXCLUDED-TITLE", "EXCLUDED-SENDER", "EXCLUDED-LINK", "EXCLUDED-BODY", "om_missing_owner", "MISSING-OWNER", "om_blank_owner", "BLANK-OWNER", `"total":99`},
		},
		{
			name:   "direct and unknown chat types",
			config: `{"inbox_exclude_direct_chats":true}`,
			raw: `{"messages":[` +
				`{"message_id":"om_visible","chat_id":"oc_visible_group","chat_name":"Visible Group","chat_type":"private","chat_mode":"group","content":{"text":"VISIBLE-BODY"}},` +
				`{"message_id":"om_direct","chat_id":"oc_direct","chat_name":"DIRECT-TITLE","chat_type":"p2p","sender":{"name":"DIRECT-SENDER"},"content":{"text":"DIRECT-BODY"}},` +
				`{"message_id":"om_unknown_type","chat_id":"oc_unknown_type","chat_name":"UNKNOWN-TYPE-TITLE","chat_type":"private","content":{"text":"UNKNOWN-TYPE-BODY"}},` +
				`{"message_id":"om_conflict_group","chat_id":"oc_conflict_group","chat_type":"group","is_group":false,"content":{"text":"CONFLICT-GROUP-BODY"}},` +
				`{"message_id":"om_unknown_owner","chat_name":"UNKNOWN-OWNER-TITLE","chat_type":"group","content":{"text":"UNKNOWN-OWNER-BODY"}}` +
				`],"total":99}`,
			blocked: []string{"oc_direct", "om_direct", "DIRECT-TITLE", "DIRECT-SENDER", "DIRECT-BODY", "oc_unknown_type", "om_unknown_type", "UNKNOWN-TYPE", "om_conflict_group", "CONFLICT-GROUP", "om_unknown_owner", "UNKNOWN-OWNER", `"total":99`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConnector(t, "success")
			setReplyVisibility(t, c, tc.config)
			out, err := c.filterReplySearch(t.Context(), "messages", json.RawMessage(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			for _, blocked := range tc.blocked {
				if strings.Contains(out, blocked) {
					t.Fatalf("filtered messages contain %q: %s", blocked, out)
				}
			}
			if !strings.Contains(out, "VISIBLE-BODY") || !strings.Contains(out, "Visible Group") {
				t.Fatalf("visible message was removed: %s", out)
			}
			var page adapter.MessagePage
			if err := json.Unmarshal([]byte(out), &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Messages) != 1 || page.Total != 1 || page.Messages[0].MessageID != "om_visible" {
				t.Fatalf("visible page = %+v", page)
			}
		})
	}
}

func TestReplyVisibilitySearchChatsFailClosed(t *testing.T) {
	raw := `{"chats":[` +
		`{"chat_id":"oc_visible_group","name":"Visible Group","chat_type":"private","chat_mode":"group"},` +
		`{"chat_id":"oc_excluded","name":"EXCLUDED-TITLE","description":"EXCLUDED-DESCRIPTION","owner_id":"EXCLUDED-OWNER","chat_type":"group"},` +
		`{"chat_id":"oc_direct","name":"DIRECT-TITLE","chat_type":"p2p"},` +
		`{"chat_id":"oc_conflict_group","name":"CONFLICT-GROUP-TITLE","chat_type":"group","is_group":false},` +
		`{"name":"MISSING-OWNER-TITLE","description":"MISSING-OWNER-DESCRIPTION","chat_type":"group"},` +
		`{"chat_id":"oc_unknown_type","name":"UNKNOWN-TYPE-TITLE","chat_type":"private"}` +
		`],"total":99}`

	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_excluded"],"inbox_exclude_direct_chats":true}`)
	out, err := c.filterReplySearch(t.Context(), "chats", json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []string{"oc_excluded", "EXCLUDED-", "oc_direct", "DIRECT-", "CONFLICT-GROUP", "MISSING-OWNER", "oc_unknown_type", "UNKNOWN-TYPE", `"total":99`} {
		if strings.Contains(out, blocked) {
			t.Fatalf("filtered chats contain %q: %s", blocked, out)
		}
	}
	var page adapter.ChatList
	if err := json.Unmarshal([]byte(out), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Chats) != 1 || page.Total != 1 || page.Chats[0].ChatID != "oc_visible_group" {
		t.Fatalf("visible page = %+v", page)
	}
}

func TestReplyVisibilitySearchCompatibilityAndMalformedResults(t *testing.T) {
	raw := json.RawMessage("{\n  \"messages\": [{\"chat_id\":\"oc_direct\",\"chat_type\":\"p2p\",\"content\":{\"text\":\"UNCHANGED\"}}], \"total\": 7\n}")
	c := testConnector(t, "success")
	out, err := c.filterReplySearch(t.Context(), "messages", raw)
	if err != nil || out != string(raw) {
		t.Fatalf("no-controls search changed provider bytes: %q, %v", out, err)
	}

	setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
	out, err = c.filterReplySearch(t.Context(), "docs", raw)
	if err != nil || out != string(raw) {
		t.Fatalf("non-chat search changed provider bytes: %q, %v", out, err)
	}
	for _, malformed := range []string{
		`{"messages":[{"chat_id":7,"content":{"text":"MALFORMED-SECRET"}}],"total":1}`,
		`{"messages":[{"chat_id":"oc_bad_flag","chat_type":"group","is_group":"true","content":{"text":"MALFORMED-SECRET"}}],"total":1}`,
		`{"messages":[{"chat_id":"oc_bad_flag_num","chat_type":"group","is_group":1,"content":{"text":"MALFORMED-SECRET"}}],"total":1}`,
		`[{"chat_id":"oc_direct","content":{"text":"MALFORMED-SECRET"}}]`,
	} {
		out, err = c.filterReplySearch(t.Context(), "messages", json.RawMessage(malformed))
		if err == nil || out != "" || strings.Contains(out+err.Error(), "MALFORMED-SECRET") {
			t.Fatalf("malformed result did not fail closed: %q, %v", out, err)
		}
	}

	out, err = c.filterReplySearch(t.Context(), "messages", json.RawMessage(`{"messages":[],"total":50,"excluded_chat":{"name":"TOP-LEVEL-SECRET"}}`))
	if err != nil || strings.Contains(out, "TOP-LEVEL-SECRET") || strings.Contains(out, `"total":50`) {
		t.Fatalf("unknown result metadata survived filtering: %s, %v", out, err)
	}

	out, err = c.filterReplySearch(t.Context(), "messages", json.RawMessage(`{"messages":[`+
		`{"message_id":"om_null","chat_id":"oc_null","chat_type":"group","is_group":null,"content":{"text":"NULL-OK"}},`+
		`{"message_id":"om_true","chat_id":"oc_true","is_group":true,"content":{"text":"TRUE-OK"}},`+
		`{"message_id":"om_false","chat_id":"oc_false","is_group":false,"content":{"text":"FALSE-DIRECT"}}`+
		`],"total":3}`))
	if err != nil {
		t.Fatalf("null/bool is_group filtering failed: %v", err)
	}
	if strings.Contains(out, "FALSE-DIRECT") || !strings.Contains(out, "NULL-OK") || !strings.Contains(out, "TRUE-OK") || !strings.Contains(out, `"is_group":true`) {
		t.Fatalf("null/bool is_group filtering output unexpected: %s", out)
	}
	var nullPage adapter.MessagePage
	if err := json.Unmarshal([]byte(out), &nullPage); err != nil || len(nullPage.Messages) != 2 || nullPage.Total != 2 {
		t.Fatalf("null/bool filtered page = %+v, %v", nullPage, err)
	}
	if nullPage.Messages[0].IsGroup != adapter.ChatGroupUnspecified || nullPage.Messages[1].IsGroup != adapter.ChatGroupTrue {
		t.Fatalf("null/bool flags = %+v", nullPage.Messages)
	}
}

func TestReplyVisibilityAtMeProjectionKeepsGroupMode(t *testing.T) {
	page := adapter.ChatListFromMessages([]adapter.Message{
		{ChatID: "oc_private_group", ChatName: "Visible Group", ChatType: "private", ChatMode: "group", IsGroup: adapter.ChatGroupTrue},
		{ChatID: "oc_null_group", ChatName: "Null Group", ChatType: "group", IsGroup: adapter.ChatGroupUnspecified},
		{ChatID: "oc_conflict_group", ChatName: "CONFLICT-GROUP", ChatType: "group", IsGroup: adapter.ChatGroupFalse},
		{ChatID: "oc_invalid_flag", ChatName: "INVALID-FLAG", ChatType: "group", IsGroup: adapter.ChatGroupFlag(9)},
	}, 10)
	if len(page.Chats) != 4 || page.Chats[0].ChatMode != "group" || page.Chats[0].IsGroup != adapter.ChatGroupTrue {
		t.Fatalf("chat projection lost group metadata: %+v", page)
	}
	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
	filtered := c.filterReplyChats(t.Context(), page)
	if len(filtered.Chats) != 2 || filtered.Total != 2 || filtered.Chats[0].ChatID != "oc_private_group" || filtered.Chats[1].ChatID != "oc_null_group" {
		t.Fatalf("at_me filtering did not reject conflicting or invalid metadata: %+v", filtered)
	}
	if !c.replyChatExcluded("oc_invalid_flag", "group", "", adapter.ChatGroupFlag(9)) {
		t.Fatal("out-of-range ChatGroupFlag did not fail closed")
	}
}

func TestReplyVisibilityUsesOnePolicySnapshotPerPage(t *testing.T) {
	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_a"]}`)
	policy := c.replyVisibilityPolicy()
	page := adapter.MessagePage{Total: 3, Messages: []adapter.Message{
		{MessageID: "om_b", ChatID: "oc_b", ChatType: "group", Content: json.RawMessage(`{"text":"B"}`)},
		{MessageID: "om_a", ChatID: "oc_a", ChatType: "group", Content: json.RawMessage(`{"text":"A"}`)},
		{MessageID: "om_c", ChatID: "oc_c", ChatType: "group", Content: json.RawMessage(`{"text":"C"}`)},
	}}
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_b"]}`)
	current := filterReplyMessagesWithPolicy(page, policy)
	if len(current.Messages) != 2 || current.Total != 2 || current.Messages[0].ChatID != "oc_b" || current.Messages[1].ChatID != "oc_c" {
		t.Fatalf("one page mixed policy snapshots: %+v", current)
	}
	next := c.filterReplyMessages(page)
	if len(next.Messages) != 2 || next.Total != 2 || next.Messages[0].ChatID != "oc_a" || next.Messages[1].ChatID != "oc_c" {
		t.Fatalf("next page did not use the fresh policy: %+v", next)
	}
}
