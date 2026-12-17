package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestBusForwardBodyGzip(t *testing.T) {
	h := newTestHub(t)
	manager, _ := connectInboxManager(t, h)
	body := []byte(`{"answer":"` + strings.Repeat("a relayed answer ", 800) + `"}`)
	const tag = `W/"snapshot"`
	type exchange struct {
		request assistantwire.HTTPRequest
		reply   assistantwire.HTTPResponse
	}
	seen := make(chan exchange, 1)
	manager.mu.Lock()
	manager.http = func(_ context.Context, req assistantwire.HTTPRequest) (any, error) {
		hdr := http.Header{"Content-Type": {"application/json"}, "Vary": {"Origin"}}
		res := assistantwire.HTTPResponse{Status: http.StatusOK, Header: hdr, Body: body}
		accept := req.AcceptBodyGzip
		hdr.Set("ETag", tag)
		hdr.Add("Vary", "Accept-Encoding")
		if slices.Contains(http.Header(req.Header).Values("If-None-Match"), tag) {
			res.Status, res.Body = http.StatusNotModified, nil
		}
		switch req.Query {
		case "scenario=old":
			accept = false
		case "scenario=unsolicited", "scenario=truncated":
			accept = true
		}
		res = res.WithBodyGzip(accept)
		if req.Query == "scenario=truncated" {
			res.Body = res.Body[:len(res.Body)-1]
		}
		seen <- exchange{req, res}
		return res, nil
	}
	manager.mu.Unlock()
	routes := h.routes()
	get := func(t *testing.T, path, accept, validator string) (*httptest.ResponseRecorder, exchange) {
		t.Helper()
		req := localRequest(http.MethodGet, path).WithContext(t.Context())
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		if accept != "" {
			req.Header.Set("Accept-Encoding", accept)
		}
		if validator != "" {
			req.Header.Set("If-None-Match", validator)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		select {
		case x := <-seen:
			return rec, x
		default:
			t.Fatalf("GET %s did not reach the manager: %d %s", path, rec.Code, rec.Body)
			return nil, exchange{}
		}
	}
	const path = "/api/v1/assistant"
	t.Run("new manager passes gzip bytes through", func(t *testing.T) {
		w, x := get(t, path, "br, gzip;q=0.8", "")
		if !x.request.AcceptBodyGzip || w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" ||
			!slices.Equal(w.Header().Values("Vary"), []string{"Origin", "Accept-Encoding"}) ||
			!bytes.Equal(x.reply.Body, w.Body.Bytes()) || !bytes.Equal(unzipBusReply(t, w.Body.Bytes()), body) {
			t.Fatalf("negotiated %v, status %d, headers %v", x.request.AcceptBodyGzip, w.Code, w.Header())
		}
		validator := w.Header().Get("ETag")
		for _, accept := range []string{"gzip", "identity"} {
			w, x := get(t, path, accept, validator)
			if validator != tag || http.Header(x.request.Header).Get("If-None-Match") != tag ||
				x.reply.Status != http.StatusNotModified || len(x.reply.Body) != 0 ||
				w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("ETag") != tag ||
				w.Header().Get("Content-Encoding") != "" || w.Header().Get("Content-Length") != "" ||
				!slices.Equal(w.Header().Values("Vary"), []string{"Origin", "Accept-Encoding"}) {
				t.Fatalf("conditional %s read: sent %q, got %d %v, %d body bytes", accept, validator, w.Code, w.Header(), w.Body.Len())
			}
		}
	})
	t.Run("old manager leaves compression to the hub", func(t *testing.T) {
		w, x := get(t, path+"?scenario=old", "gzip", "")
		if !x.request.AcceptBodyGzip || !bytes.Equal(x.reply.Body, body) || w.Code != http.StatusOK ||
			w.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(unzipBusReply(t, w.Body.Bytes()), body) {
			t.Fatalf("negotiated %v, status %d, headers %v", x.request.AcceptBodyGzip, w.Code, w.Header())
		}
	})
	t.Run("identity request", func(t *testing.T) {
		for _, scenario := range []string{"", "?scenario=unsolicited"} {
			w, x := get(t, path+scenario, "gzip;q=0, *;q=1", "")
			if x.request.AcceptBodyGzip || w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" ||
				!bytes.Equal(w.Body.Bytes(), body) || w.Header().Get("ETag") != tag {
				t.Fatalf("%s: negotiated %v, status %d, headers %v", scenario, x.request.AcceptBodyGzip, w.Code, w.Header())
			}
		}
	})
	t.Run("truncated gzip fails before forwarding", func(t *testing.T) {
		w, x := get(t, path+"?scenario=truncated", "", "")
		if x.request.AcceptBodyGzip || w.Code != http.StatusBadGateway || w.Header().Get("Content-Encoding") != "" || w.Header().Get("ETag") != "" {
			t.Fatalf("negotiated %v, status %d, headers %v", x.request.AcceptBodyGzip, w.Code, w.Header())
		}
	})
}

func TestBusManagerBodyGzip(t *testing.T) {
	h := newTestHub(t)
	e := withKB(t, h)
	const id = "gzip-fixture"
	err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: id, Title: "Fixture",
		Content: strings.Repeat("A synthetic document paragraph. ", 500)})
	if err != nil {
		t.Fatal(err)
	}
	connectAssistant(t, h)
	req := assistantwire.HTTPRequest{Method: http.MethodGet, Path: "/api/v1/kb/docs/" + id}
	var plain, packed assistantwire.HTTPResponse
	if err := h.callHTTP(t.Context(), busAssistant, req, &plain); err != nil {
		t.Fatal(err)
	}
	req.AcceptBodyGzip = true
	if err := h.callHTTP(t.Context(), busAssistant, req, &packed); err != nil {
		t.Fatal(err)
	}
	if plain.Status != http.StatusOK || len(plain.Body) < 8<<10 || http.Header(plain.Header).Get("Content-Encoding") != "" ||
		packed.Status != http.StatusOK || http.Header(packed.Header).Get("Content-Encoding") != "gzip" ||
		!bytes.Equal(unzipBusReply(t, packed.Body), plain.Body) {
		t.Fatalf("old request: %d %v, %d bytes; gzip request: %d %v", plain.Status, plain.Header, len(plain.Body), packed.Status, packed.Header)
	}
}

func TestReadsBusReply(t *testing.T) {
	w := httptest.NewRecorder()
	for _, tc := range []struct {
		method, path string
		writer       http.ResponseWriter
		want         bool
	}{
		{http.MethodGet, "/api/v1/assistant", w, false},
		{http.MethodGet, "/api/v1/inbox", w, true},
		{http.MethodPost, "/api/v1/translate", w, true},
		{http.MethodGet, "/api/v1/assistant/search", w, true},
		{http.MethodPost, assistantwire.AiSearchPath, w, true},
		{http.MethodDelete, "/api/v1/assistant/conversations/c1", w, true},
		{http.MethodPost, "/api/v1/machines/m1/deploy", w, true},
		{http.MethodGet, "/api/v1/tasks", newBufferedWriter(), true},
		{http.MethodPost, "/api/v1/interactions/c1/resolve", routeLanguageWriter{ResponseWriter: &clientOpWriter{}}, true},
		{http.MethodPost, "/api/v1/todos", &keptRecorder{ResponseWriter: w}, true},
		{http.MethodPost, "/api/v1/assistant/conversations/c1/messages", &bufferedResponse{}, true},
	} {
		if got := readsBusReply(tc.writer, httptest.NewRequest(tc.method, tc.path, nil)); got != tc.want {
			t.Errorf("%s %s (%T): reads reply = %v, want %v", tc.method, tc.path, tc.writer, got, tc.want)
		}
	}
}

func unzipBusReply(t *testing.T, raw []byte) []byte {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	body, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return body
}
