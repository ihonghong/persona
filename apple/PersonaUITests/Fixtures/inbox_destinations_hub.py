"""Opt-in Inbox offers and turn receipts for InboxHandOffPickerTests, over the stock UI mock."""
import json
import os
from pathlib import Path
import sys
import tempfile
from urllib.parse import parse_qs, unquote, urlsplit

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "scripts/mock"))

ITEM = "lark:oc_demo1:100"
DETAIL = "/api/v1/inbox/" + ITEM
TURNS = "/api/v1/assistant/turns/"


def fixture(hub):
    chats = [hub.assistant_sess(f"ch-{i}", f"Topic {i}", i, "Latest") for i in range(1, 9)]
    chats[6].update(status="offline", state="offline")
    hub.ASSISTANT.extend(chats)
    # An unpinned direction must not displace ordinary pins.
    hub.MOCK_LEADERS[:] = ["ch-5"]
    original_state = hub.assistant_state

    def assistant_state(space="", archived=False):
        state = original_state(space, archived)
        if not space:
            state.update(conversation_pins_supported=True, conversation_pins_orthogonal=True,
                         pinned_conversations=[dict(machine_id="server", conversation_id=s) for s in ("ch-7", "ch-6")])
        return state

    hub.assistant_state = assistant_state
    # A hit outside the offers must not appear, even when the same history text matches.
    for sid in ("ch-7", "ch-8"):
        hub.ITEMS[sid] = [dict(id="history", seq=1, role="user", kind="text", text="lapis notes", ts=hub.ago(99))]
    hub.SESSIONS[:] = [hub.sess("server", f"ag-{i}", f"Worker {i:02d}", "/example", "idle", "idle",
                                "Project", 1, str(i), i, i, "Ready") for i in range(1, 16)]
    hub.PINS["sessions"] = ["server/ag-15", "server/ag-14"]
    item = next(x for x in hub.INBOX if x["id"] == ITEM)
    offered = [dict(machine_id="server", session_id=c["session_id"], title=c["title"], active_at=c["updated_at"])
               for c in chats[:7]]
    blocked = [dict(machine_id="server", session_id=r, title="Blocked " + r, reason=r)
               for r in ("archived", "stopped", "read_only")]
    receipts = {}
    polls = []

    class Handler(hub.H):
        def do_GET(self):
            url = urlsplit(self.path)
            path, query = unquote(url.path), parse_qs(url.query)
            if path == DETAIL and query.get("handoff_conversations") == ["all"] and query.get("handoff_resume") == ["1"]:
                page = hub.inbox_page(dict(item, context=item["preview"]), "en")
                page["handoff"].update(conversations=offered, more_conversations=0)
                return self.send_json(dict(page, handoff_unavailable=blocked))
            if path.startswith(TURNS):
                op = path[len(TURNS):]
                if op not in receipts:
                    return self.send_json({"error": "Unknown turn"}, 404)
                polls.append(op)
                return self.send_json(dict(operation_id=op, state="done", session=receipts[op]))
            if path == "/mock/inbox-destinations":
                return self.send_json(dict(sessions=list(receipts.values()), polls=len(polls)))
            return super().do_GET()

        def do_POST(self):
            if unquote(urlsplit(self.path).path) != DETAIL + "/handoff/queue":
                return super().do_POST()
            request = json.loads(self.body())
            op, target = request.get("client_id"), request.get("session")
            if not op or target != {"machine_id": "server", "session_id": "ch-7"} or "Keep this" not in request.get("text", ""):
                return self.send_json({"error": "Unexpected destination or draft"}, 409)
            receipts[op] = target
            return self.send_json(dict(operation_id=op, state="queued", target=target), 202)

    return Handler


def main():
    with tempfile.TemporaryDirectory(prefix="inbox-picker-") as home:
        for key in list(os.environ):
            if key.startswith("MOCK_"):
                del os.environ[key]
        os.environ.update(HOME=home, PORT="0", MOCK_MANAGERS="1", MOCK_INBOX_EVENTS="1", MOCK_SESSIONS_LIST="1")
        import mock_hub as hub
        with hub.ThreadingHTTPServer(("127.0.0.1", 0), fixture(hub)) as server:
            hub.PORT = server.server_port
            hub.ENDPOINTS.append(hub.endpoint("127.0.0.1", hub.PORT, "http", "lan"))
            print(f"mock hub on 127.0.0.1:{hub.PORT}", flush=True)
            server.serve_forever()


if __name__ == "__main__":
    main()
