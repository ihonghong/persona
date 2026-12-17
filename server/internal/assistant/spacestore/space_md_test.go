package spacestore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	doc "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

const slug = "qa-plain"
const begin = "<!-- persona:managed:state:begin -->"
const end = "<!-- persona:managed:state:end -->"
const initial = "template\n" + begin + "\n" + end + "\n"
const original = "before\n" + begin + "\nold\n" + end + "\nafter"
const latest = "changed\n" + begin + "\nnew\n" + end + "\nrest"

type fleet struct {
	template             string
	devices              []w.Device
	trusted              []string
	archived, sensitive  bool
	blocked, old, former string
	files                map[string]string
	ops                  []string
	hook                 func(string, w.SpaceMDCall) string
}

func (f *fleet) Template(context.Context, string) string { return f.template }
func (f *fleet) Directory(context.Context, string) string {
	if f.archived {
		return ""
	}
	return "tracks/" + slug
}
func (f *fleet) Machines(context.Context, string) (string, []w.Device, []string, bool, error) {
	return f.trusted[0], f.devices, f.trusted, f.sensitive, nil
}
func (f *fleet) Original(_ context.Context, id string) bool   { return id == f.former }
func (f *fleet) Controlled(_ context.Context, id string) bool { return id != f.blocked }
func (f *fleet) Announced(id string) bool                     { return id != f.old }
func (f *fleet) Prepare(_ context.Context, id, slug string) error {
	f.ops = append(f.ops, id+":prepare")
	if _, ok := f.files[id]; !ok {
		f.files[id] = f.template
	}
	return nil
}
func (f *fleet) Call(_ context.Context, id string, c w.SpaceMDCall) (w.SpaceMD, error) {
	f.ops = append(f.ops, id+":"+c.Op)
	if f.hook != nil {
		if why := f.hook(id, c); why != "" {
			if why == "offline" {
				return w.SpaceMD{}, errors.New("offline")
			}
			return w.SpaceMD{Refused: why}, nil
		}
	}
	text, ok := f.files[id]
	if !ok {
		return w.SpaceMD{Refused: w.SpaceMDMissing}, nil
	}
	edit := doc.Read(text)
	switch c.Op {
	case w.SpaceMDPutHuman:
		if c.BaseDigest != doc.Read(text).Digest {
			return w.SpaceMD{Refused: w.SpaceMDStale}, nil
		}
		edit = doc.ApplyHumanEdit(text, c.Content)
	case w.SpaceMDPutState:
		edit = doc.ApplyStateUpdate(text, c.State)
	}
	if edit.Refused != "" {
		return w.SpaceMD{Refused: edit.Refused}, nil
	}
	text = edit.Content
	f.files[id] = text
	return w.SpaceMD{Content: text, Digest: doc.Read(text).Digest, State: doc.Read(text).State}, nil
}

func fixture(t *testing.T) (*Store, *fleet) {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PostgreSQL fixture required")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err = d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	f := &fleet{template: initial, devices: []w.Device{{ID: "node-a", Online: true}}, trusted: []string{"node-a"}, files: map[string]string{"node-a": original}}
	s := New(t.Context(), d, f, t.Logf)
	t.Cleanup(func() { s.Wait(context.Background(), slug) })
	return s, f
}
func seed(t *testing.T, s *Store, text, machine string) db.SpaceDoc {
	t.Helper()
	v, err := s.db.InitSpaceDoc(t.Context(), db.SpaceDoc{Slug: slug, Content: text, Digest: doc.Read(text).Digest, Machine: machine, Source: "imported_node"})
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func change(t *testing.T, s *Store, v db.SpaceDoc, text string) db.SpaceDoc {
	t.Helper()
	next := v
	next.Content, next.Digest = text, doc.Read(text).Digest
	next, err := s.db.ChangeSpaceDoc(t.Context(), v, next, "reconcile", "")
	if err != nil {
		t.Fatal(err)
	}
	return next
}
func read(t *testing.T, s *Store) db.SpaceDoc {
	t.Helper()
	v, err := s.db.SpaceDoc(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func wait(t *testing.T, s *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Wait(ctx, slug); err != nil {
		t.Fatal(err)
	}
}
func request(t *testing.T, s *Store, method string, in w.SpaceMDPut, status int) string {
	t.Helper()
	b, _ := json.Marshal(in)
	r := httptest.NewRequestWithContext(t.Context(), method, "/", strings.NewReader(string(b)))
	r.SetPathValue("slug", slug)
	out := httptest.NewRecorder()
	s.ServeHTTP(out, r)
	if out.Code != status {
		t.Fatalf("%s: got %d want %d: %s", method, out.Code, status, out.Body)
	}
	return out.Body.String()
}
func provisional(t *testing.T, s *Store, f *fleet) {
	t.Helper()
	s.Remember(t.Context(), "node-a")
	f.devices[0].Online = false
	if !strings.Contains(request(t, s, "GET", w.SpaceMDPut{}, 200), `"provisional":true`) {
		t.Fatal("expected temporary document")
	}
}

func TestSpaceDocWriteThrough(t *testing.T) {
	s, f := fixture(t)
	seed(t, s, latest, "")
	f.files["node-a"] = strings.Replace(original, "\nold\n", "new", 1)
	if doc.Read(f.files["node-a"]).State != doc.Read(latest).State {
		t.Fatal("fixture must differ only in framing within the block")
	}
	s.Signal(slug, true)
	wait(t, s)
	if !slices.Equal(f.ops, []string{"node-a:get", "node-a:put_state", "node-a:put_human", "node-a:prepare"}) || f.files["node-a"] != latest {
		t.Fatal(f.ops, f.files)
	}
	if d, err := s.db.SpaceNodeSync(t.Context(), slug, "node-a"); err != nil || d != doc.Read(latest).Digest {
		t.Fatal(d, err)
	}
	for _, why := range []string{w.SpaceMDNoState, w.SpaceMDManaged} {
		t.Run(why, func(t *testing.T) {
			s, f := fixture(t)
			seed(t, s, latest, "")
			f.hook = func(_ string, c w.SpaceMDCall) string {
				if c.Op == w.SpaceMDPutState {
					return why
				}
				return ""
			}
			s.Signal(slug, true)
			wait(t, s)
			s.Signal(slug, true)
			wait(t, s)
			if len(f.ops) != 2 || s.lane(slug).manual["node-a"] == "" {
				t.Fatal(f.ops)
			}
		})
	}
}

func TestSpaceDocWriteThroughOutOfOrder(t *testing.T) {
	s, f := fixture(t)
	v := seed(t, s, original, "node-a")
	started, resume := make(chan struct{}), make(chan struct{})
	first := true
	f.hook = func(_ string, c w.SpaceMDCall) string {
		if first && c.Op == w.SpaceMDPutHuman {
			first = false
			close(started)
			<-resume
			return w.SpaceMDStale
		}
		return ""
	}
	request(t, s, "PUT", w.SpaceMDPut{Content: "one" + original, BaseDigest: v.Digest}, 200)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal(f.ops)
	}
	v = read(t, s)
	request(t, s, "PUT", w.SpaceMDPut{Content: "two" + original, BaseDigest: v.Digest, BaseRevision: v.Revision}, 200)
	close(resume)
	wait(t, s)
	if f.files["node-a"] != "two"+original || read(t, s).Revision != 3 {
		t.Fatal(f.ops, f.files)
	}
}

func TestSpaceDocRollbackReconcile(t *testing.T) {
	s, f := fixture(t)
	seed(t, s, initial, "node-a")
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	f.trusted = []string{"node-b", "node-a"}
	f.files["node-b"] = "unrelated" + original
	s.Signal(slug, false)
	wait(t, s)
	if v := read(t, s); v.Content != original || v.Source != "human_edit" || v.Revision != 2 || f.files["node-b"] != original {
		t.Fatal(v, f.ops)
	}
	f.ops = nil
	s.Signal(slug, false)
	wait(t, s)
	if len(f.ops) != 0 {
		t.Fatal(f.ops)
	}
}

func TestSpaceDocReconcileSkipsOutOfOrderHistoryDigest(t *testing.T) {
	s, f := fixture(t)
	v := seed(t, s, initial, "node-a")
	v = change(t, s, v, original)
	v = change(t, s, v, latest)
	s.Signal(slug, false)
	wait(t, s)
	if read(t, s) != v || f.files["node-a"] != latest {
		t.Fatal(f.ops, read(t, s))
	}
}
func TestSpaceDocReconcileSkipsPartialWriteThroughDigest(t *testing.T) {
	s, f := fixture(t)
	v := seed(t, s, original, "node-a")
	v = change(t, s, v, latest)
	f.hook = func(_ string, c w.SpaceMDCall) string {
		if c.Op == w.SpaceMDPutHuman {
			return "offline"
		}
		return ""
	}
	s.Signal(slug, true)
	wait(t, s)
	if s.lane(slug).intermediate["node-a"] != doc.Read(f.files["node-a"]).Digest || f.files["node-a"] == latest {
		t.Fatal(f.ops)
	}
	f.hook = nil
	restarted := New(t.Context(), s.db, f, t.Logf)
	restarted.Signal(slug, false)
	wait(t, restarted)
	if read(t, s) != v || f.files["node-a"] != latest {
		t.Fatal(f.ops, read(t, s))
	}
}

func TestSpaceDocProvisionalPutRejected(t *testing.T) {
	s, f := fixture(t)
	provisional(t, s, f)
	v := read(t, s)
	b := request(t, s, "PUT", w.SpaceMDPut{Content: "unsafe", BaseDigest: v.Digest}, 409)
	if !strings.Contains(b, w.SpaceMDProvisional) || read(t, s) != v || len(f.ops) != 0 {
		t.Fatal(b, f.ops)
	}
}

func TestSpaceDocProvisionalReconcilePreservesHumanContent(t *testing.T) {
	s, f := fixture(t)
	provisional(t, s, f)
	if err := s.PutState(t.Context(), slug, "new"); err != nil {
		t.Fatal(err)
	}
	wait(t, s)
	f.devices[0].Online = true
	s.BeforePrepare(t.Context(), slug, "node-a")
	wait(t, s)
	want := strings.Replace(original, "old", "new", 1)
	if v := read(t, s); v.Provisional || v.Content != want || f.files["node-a"] != want {
		t.Fatal(v, f.files, f.ops)
	}
}
func TestSpaceDocProvisionalNoWriteThroughBeforeReconcile(t *testing.T) {
	s, f := fixture(t)
	provisional(t, s, f)
	f.devices[0].Online = true
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	f.files["node-b"] = initial
	f.hook = func(id string, c w.SpaceMDCall) string {
		if id == "node-a" {
			return "offline"
		}
		return ""
	}
	if err := s.PutState(t.Context(), slug, "new"); err != nil {
		t.Fatal(err)
	}
	wait(t, s)
	if !read(t, s).Provisional || doc.Read(f.files["node-b"]).State != "new" {
		t.Fatal(f.ops)
	}
	for _, op := range f.ops {
		if strings.HasPrefix(op, "node-a:") && op != "node-a:get" {
			t.Fatal(op)
		}
	}
	f.hook = nil
	s.Signal(slug, true)
	wait(t, s)
	if read(t, s).Content != strings.Replace(original, "old", "new", 1) {
		t.Fatal(f.ops, read(t, s))
	}
}

func TestSpaceDocProvisionalStaleCandidateExpires(t *testing.T) {
	for _, action := range []string{"expired", "downgraded", "adopt"} {
		t.Run(action, func(t *testing.T) {
			s, f := fixture(t)
			if action != "adopt" {
				f.trusted = []string{"", "node-a"}
			} // An incidental host can retire.
			provisional(t, s, f)
			switch action {
			case "expired":
				if err := s.db.PutSetting(t.Context(), seenKey+"node-a", time.Now().Add(-15*24*time.Hour)); err != nil {
					t.Fatal(err)
				}
			case "downgraded":
				f.old = "node-a"
				s.Remember(t.Context(), "node-a")
			case "adopt":
				request(t, s, "POST", w.SpaceMDPut{}, 200)
				request(t, s, "POST", w.SpaceMDPut{}, 200)
			}
			request(t, s, "GET", w.SpaceMDPut{}, 200)
			wait(t, s)
			if read(t, s).Provisional {
				t.Fatal("still waiting")
			}
			f.devices[0].Online = true
			f.old = ""
			s.Signal(slug, true)
			wait(t, s)
			h, err := s.db.SpaceDocHistory(t.Context(), slug)
			if err != nil || len(h) != 1 || h[0].Content != original || read(t, s).Content != initial || f.files["node-a"] != initial {
				t.Fatal(h, err, f.ops)
			}
		})
	}
}

func TestSpaceDocMultiMachineProbeMissing(t *testing.T) {
	s, f := fixture(t)
	delete(f.files, "node-a")
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	f.trusted = append(f.trusted, "node-b")
	f.files["node-b"] = original
	request(t, s, "GET", w.SpaceMDPut{}, 200)
	if v := read(t, s); v.Machine != "node-b" || v.Content != original || v.Provisional {
		t.Fatal(v, f.ops)
	}
}
func TestSpaceDocWorkMachineExcluded(t *testing.T) {
	s, f := fixture(t)
	f.blocked = "node-a"
	f.sensitive = true
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	request(t, s, "GET", w.SpaceMDPut{}, 200)
	wait(t, s)
	if len(f.ops) != 0 || read(t, s).Content != initial {
		t.Fatal(f.ops)
	}
}
func TestSpaceDocArchived404(t *testing.T) {
	s, f := fixture(t)
	v := seed(t, s, latest, "node-a")
	f.archived = true
	for _, method := range []string{"GET", "PUT", "POST"} {
		request(t, s, method, w.SpaceMDPut{}, 404)
	}
	if s.PutState(t.Context(), slug, "x") == nil {
		t.Fatal("archived write")
	}
	s.Signal(slug, true)
	wait(t, s)
	if len(f.ops) != 0 || read(t, s) != v {
		t.Fatal(f.ops)
	}
}

func TestSpaceDocRevisionCompatibility(t *testing.T) {
	s, f := fixture(t)
	v := seed(t, s, original, "node-a")
	in := w.SpaceMDPut{Content: original, BaseDigest: v.Digest}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var older struct {
		Content    string `json:"content"`
		BaseDigest string `json:"base_digest"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&older); err != nil || older.BaseDigest != v.Digest {
		t.Fatal(err, older)
	}
	request(t, s, "PUT", in, 200)
	in.BaseRevision = v.Revision + 1
	body := request(t, s, "PUT", in, 409)
	if !strings.Contains(body, v.Digest) || read(t, s) != v || len(f.ops) != 0 {
		t.Fatal(body, f.ops)
	}
}

func TestSpaceDocImportLimitAndMissing(t *testing.T) {
	s, f := fixture(t)
	f.hook = func(string, w.SpaceMDCall) string { return w.SpaceMDTooLarge }
	request(t, s, "GET", w.SpaceMDPut{}, 413)
	if read(t, s).Revision != 0 {
		t.Fatal("oversize document replaced")
	}
	f.hook = nil
	delete(f.files, "node-a")
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	request(t, s, "GET", w.SpaceMDPut{}, 200)
	wait(t, s)
	if read(t, s).Provisional || f.files["node-a"] != initial || slices.Contains(f.ops, "node-b:prepare") {
		t.Fatal(f.ops)
	}
}

func TestSpaceDocInitNew(t *testing.T) {
	s, f := fixture(t)
	f.devices = nil
	if err := s.InitNew(t.Context(), slug, initial); err != nil {
		t.Fatal(err)
	}
	wait(t, s)
	if err := s.InitNew(t.Context(), slug, original); err != nil {
		t.Fatal(err)
	}
	wait(t, s)
	if v := read(t, s); v.Content != initial || v.Provisional || v.Revision != 1 || len(v.Epoch) != 32 || len(f.ops) != 0 {
		t.Fatal(v, f.ops)
	}
}

func TestSpaceDocStaleProbeDoesNotAdoptTemporaryCopy(t *testing.T) {
	s, f := fixture(t)
	provisional(t, s, f)
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	f.files["node-b"] = initial
	if err := s.PutState(t.Context(), slug, "new"); err != nil {
		t.Fatal(err)
	}
	wait(t, s)
	f.trusted = append(f.trusted, "node-b")
	request(t, s, "GET", w.SpaceMDPut{}, 200)
	if !read(t, s).Provisional {
		t.Fatal("temporary delivery treated as original")
	}
}

func TestSpaceDocDeliveryRechecksCandidate(t *testing.T) {
	s, f := fixture(t)
	provisional(t, s, f)
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	f.files["node-b"] = original
	f.hook = func(id string, c w.SpaceMDCall) string {
		if id == "node-b" && c.Op == w.SpaceMDGet {
			f.trusted = append(f.trusted, id)
		}
		return ""
	}
	if err := s.PutState(t.Context(), slug, "new"); err != nil {
		t.Fatal(err)
	}
	wait(t, s)
	if f.files["node-b"] != original || len(f.ops) != 1 {
		t.Fatal(f.ops)
	}
}

func TestSpaceDocPreparedDirectory(t *testing.T) {
	s, f := fixture(t)
	seed(t, s, original, "node-a")
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	s.Signal(slug, true)
	wait(t, s)
	if _, exists := f.files["node-b"]; exists {
		t.Fatal("unexpected directory")
	}
	f.files["node-b"] = initial
	s.Prepared(t.Context(), slug, "node-b", doc.Read(initial).Digest)
	wait(t, s)
	if f.files["node-b"] != original {
		t.Fatal(f.ops)
	}
}

func TestSpaceDocReconnectGrace(t *testing.T) {
	s, f := fixture(t)
	f.trusted = []string{"", "node-a"}
	s.Remember(t.Context(), "node-a")
	f.old = "node-a"
	request(t, s, "GET", w.SpaceMDPut{}, 200)
	if !read(t, s).Provisional || len(f.ops) > 0 {
		t.Fatal(f.ops)
	}
	f.devices[0].Reachable = true
	request(t, s, "GET", w.SpaceMDPut{}, 200)
	wait(t, s)
	if read(t, s).Provisional {
		t.Fatal("live older node still blocks editing")
	}
}

func TestSpaceDocRejectsMalformedEdit(t *testing.T) {
	s, _ := fixture(t)
	v := seed(t, s, original, "node-a")
	for _, text := range []string{"\xff", `\ud800`, `\uDc00`, `\ud800\u0041`, `\u0000`, `x"}{}`} {
		r := httptest.NewRequestWithContext(t.Context(), "PUT", "/", strings.NewReader(`{"base_digest":"`+v.Digest+`","content":"`+text+`"}`))
		r.SetPathValue("slug", slug)
		out := httptest.NewRecorder()
		s.ServeHTTP(out, r)
		if out.Code != 400 || read(t, s) != v {
			t.Fatal(out.Code, out.Body)
		}
	}
}

func TestSpaceDocOfflineOriginalWithoutHelloStaysProvisional(t *testing.T) {
	for _, kind := range []string{"primary", "former"} {
		t.Run(kind, func(t *testing.T) {
			s, f := fixture(t)
			if kind == "former" {
				f.trusted = []string{"node-b", "node-a"}
				f.former = "node-a"
				f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
				f.files["node-b"] = initial
			}
			f.devices[0].Online = false
			f.files["node-a"] = "\t  " + original + "\r\n"
			want := f.files["node-a"]
			if !strings.Contains(request(t, s, "GET", w.SpaceMDPut{}, 200), `"provisional":true`) {
				t.Fatal(read(t, s))
			}
			b := request(t, s, "PUT", w.SpaceMDPut{BaseDigest: read(t, s).Digest, Content: "unsafe"}, 409)
			if !strings.Contains(b, "/space-md/adopt") {
				t.Fatal(b)
			}
			wait(t, s)
			for _, op := range f.ops {
				if op != "node-b:get" {
					t.Fatal(f.ops)
				}
			}
			f.devices[0].Online = true
			s.Signal(slug, true)
			wait(t, s)
			if v := read(t, s); v.Provisional || v.Content != want || f.files["node-a"] != want {
				t.Fatal(v, f.ops)
			}
		})
	}
}

func TestSpaceDocUnknownHostWindowSurvivesRestart(t *testing.T) {
	s, f := fixture(t)
	if s.windowStart.IsZero() {
		t.Fatal("no startup baseline")
	}
	f.trusted = []string{"", "node-a"}
	f.devices = nil
	request(t, s, "GET", w.SpaceMDPut{}, 200)
	if !read(t, s).Provisional {
		t.Fatal("unseen recent host excluded")
	}
	at := time.Now().UTC().Add(-15 * 24 * time.Hour)
	if err := s.db.PutSetting(t.Context(), windowKey, at); err != nil {
		t.Fatal(err)
	}
	again := New(t.Context(), s.db, f, t.Logf)
	if !again.windowStart.Equal(at) {
		t.Fatal(again.windowStart)
	}
	f.former = "node-a"
	request(t, again, "GET", w.SpaceMDPut{}, 200)
	if !read(t, s).Provisional {
		t.Fatal("unverified former machine excluded")
	}
	f.former = ""
	request(t, again, "GET", w.SpaceMDPut{}, 200)
	wait(t, again)
	if read(t, s).Provisional {
		t.Fatal("incidental host did not expire")
	}
}

func TestSpaceDocProbeConcurrentState(t *testing.T) {
	for _, conflicts := range []int{1, 2} {
		s, f := fixture(t)
		provisional(t, s, f)
		f.devices[0].Online = true
		attempts := 0
		f.hook = func(_ string, c w.SpaceMDCall) string {
			if c.Op == w.SpaceMDGet && attempts < conflicts {
				attempts++
				if err := s.PutState(t.Context(), slug, strings.Repeat("x", attempts)); err != nil {
					t.Fatal(err)
				}
			}
			return ""
		}
		status := 200
		if conflicts == 2 {
			status = 409
		}
		request(t, s, "GET", w.SpaceMDPut{}, status)
		wait(t, s)
		if v := read(t, s); v.Provisional || v.Content != strings.Replace(original, "old", strings.Repeat("x", conflicts), 1) {
			t.Fatal(v)
		}
	}
}

func TestSpaceDocConcurrentRollbackEdits(t *testing.T) {
	s, f := fixture(t)
	base := seed(t, s, initial, "node-a")
	if err := s.db.MarkSpaceSynced(t.Context(), base, "node-b"); err != nil {
		t.Fatal(err)
	}
	f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
	f.files["node-b"] = latest
	warned := false
	s.log = func(format string, args ...any) {
		if strings.Contains(format, "conflicting rollback") {
			warned = true
		}
	}
	s.Signal(slug, false)
	wait(t, s)
	h, err := s.db.SpaceDocHistory(t.Context(), slug)
	if err != nil || !warned || len(h) != 2 || h[0].Content != latest || read(t, s).Content != original || f.files["node-b"] != original {
		t.Fatal(err, h, warned, f.ops)
	}
}

func TestSpaceDocRequestLimits(t *testing.T) {
	s, _ := fixture(t)
	if !pairedEscapes([]byte(`"\ud83d\ude00\\udc00"`)) {
		t.Fatal("valid unicode refused")
	}
	request(t, s, "PUT", w.SpaceMDPut{Content: strings.Repeat("x", 512<<10), BaseDigest: "x"}, 413)
}

func TestSpaceDocRefusedWritesStayLocal(t *testing.T) {
	s, f := fixture(t)
	v := seed(t, s, original, "node-a")
	for input, status := range map[string]int{
		`{"content":"x","base_digest":""}`: 400, `{"content":"x","base_digest":"1","extra":true}`: 400, "{": 400,
		`{"content":"x","base_digest":"stale"}`: 409, `{"content":"x","base_digest":"` + v.Digest + `"}`: 400,
	} {
		r := httptest.NewRequestWithContext(t.Context(), "PUT", "/", strings.NewReader(input))
		r.SetPathValue("slug", slug)
		out := httptest.NewRecorder()
		s.ServeHTTP(out, r)
		if out.Code != status {
			t.Fatal(input, out.Code, out.Body)
		}
	}
	wait(t, s)
	if len(f.ops) != 0 || read(t, s) != v {
		t.Fatal(f.ops)
	}
}

func TestSpaceDocReadAfterDisconnect(t *testing.T) {
	s, f := fixture(t)
	v := seed(t, s, original, "node-a")
	request(t, s, "PUT", w.SpaceMDPut{Content: "added notes" + original, BaseDigest: v.Digest}, 200)
	wait(t, s)
	f.devices = nil
	f.ops = nil
	if body := request(t, s, "GET", w.SpaceMDPut{}, 200); !strings.Contains(body, "added notes") || len(f.ops) != 0 {
		t.Fatal(body, f.ops)
	}
}

func TestSpaceDocSeededTemplateDriftStaysProvisional(t *testing.T) {
	for _, kind := range []string{"primary", "former"} {
		t.Run(kind, func(t *testing.T) {
			s, f := fixture(t)
			ctx := t.Context()
			f.devices[0].Online = false
			f.devices = append(f.devices, w.Device{ID: "node-b", Online: true})
			f.trusted = []string{"node-a", "node-b"}
			if kind == "former" {
				// No current primary. The session host appears before the original.
				f.trusted = []string{"", "node-b", "node-a"}
				f.former = "node-a"
			}
			want := "\t" + original + "\r\n"
			f.files["node-a"] = want
			request(t, s, "GET", w.SpaceMDPut{}, 200)
			if !read(t, s).Provisional {
				t.Fatal("offline original was not protected")
			}
			s.BeforePrepare(ctx, slug, "node-b")
			if err := f.Prepare(ctx, "node-b", slug); err != nil {
				t.Fatal(err)
			}
			s.Prepared(ctx, slug, "node-b", doc.Read(f.files["node-b"]).Digest)
			wait(t, s)
			f.template = "renamed " + initial
			body := request(t, s, "GET", w.SpaceMDPut{}, 200)
			if !strings.Contains(body, `"provisional":true`) || f.files["node-b"] != initial {
				t.Fatal(body, f.ops)
			}
			request(t, s, "PUT", w.SpaceMDPut{BaseDigest: read(t, s).Digest, Content: "unsafe"}, 409)
			s.Signal(slug, true)
			wait(t, s)
			if !read(t, s).Provisional || f.files["node-b"] != initial {
				t.Fatal("seed became authoritative", f.ops)
			}
			f.devices[0].Online = true
			s.Signal(slug, true)
			wait(t, s)
			if v := read(t, s); v.Provisional || v.Machine != "node-a" || v.Content != want || f.files["node-a"] != want {
				t.Fatal(v, f.ops)
			}
		})
	}
}
