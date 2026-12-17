//persona:layer application
package weeklyreview

import (
	"context"
	"embed"
	"errors"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed manifest.json
var Manifest []byte

//go:embed locales prompts
var resources embed.FS

type service struct {
	*runState
	lang string
	loc  *time.Location
}

type runState struct {
	hub           *ext.Hub
	client        *ext.HubHTTPClient
	now           func() time.Time
	ready         chan struct{}
	wake          chan struct{}
	startup       sync.Mutex
	workers       sync.WaitGroup
	mu            sync.Mutex
	callMu        sync.Mutex
	digested      string
	digestRetryAt time.Time
}

func newService() *service {
	return &service{runState: &runState{now: time.Now, ready: make(chan struct{}), wake: make(chan struct{}, 1)}}
}

func (svc *service) current(ctx context.Context) *service {
	info, err := svc.hub.RuntimeInfo(ctx)
	if err != nil {
		return svc
	}
	return &service{runState: svc.runState, loc: location(info.Timezone), lang: language(info.Locale)}
}

func (svc *service) inZone(name string) *service {
	if name == "" || name == svc.loc.String() {
		return svc
	}
	return &service{runState: svc.runState, loc: location(name), lang: svc.lang}
}

func Program() ext.Program { return newService().program() }

func (svc *service) program() ext.Program {
	return ext.Program{ID: "weekly-review", Version: "1.0.0", Manifest: Manifest,
		Init: svc.initialize, HTTP: svc.routes(),
		UI: map[string]ext.Page{"reviews": {Render: svc.render, Action: svc.action}},
	}
}

func (svc *service) initialize(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
	svc.startup.Lock()
	defer svc.startup.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	svc.loc, svc.lang, svc.hub = location(init.Hub.Timezone), language(init.Hub.Locale), hub
	svc.client, _ = init.HubHTTPClient()
	svc.workers.Go(func() { svc.run(ctx) })
	svc.workers.Go(func() { svc.meetingLoop(ctx) })
	close(svc.ready)
	return nil, nil
}

func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(Manifest)
		return err
	}
	socket := ext.Env().Socket
	if socket == "" {
		return errors.New("missing extension HTTP socket")
	}
	svc := newService()
	program := svc.program()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveHTTP, err := ext.BindHTTP(ctx, socket, program.HTTP)
	if err != nil {
		return err
	}
	httpDone := make(chan error, 1)
	go func() {
		httpDone <- serveHTTP()
		stop()
	}()
	rpcDone := make(chan error, 1)
	go func() { rpcDone <- ext.Serve(ctx, os.Stdin, os.Stdout, program) }()
	select {
	case <-ctx.Done():
	case err = <-rpcDone:
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	stop()
	svc.startup.Lock()
	svc.workers.Wait()
	svc.startup.Unlock()
	return errors.Join(err, <-httpDone)
}

func (svc *service) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/weekly-reviews", svc.listRoute)
	mux.HandleFunc("GET /api/v1/weekly-reviews/{id}", svc.getRoute)
	mux.HandleFunc("POST /api/v1/weekly-reviews", svc.startRoute)
	mux.HandleFunc("POST /api/v1/weekly-reviews/{id}/meeting", svc.meetingRoute)
	mux.HandleFunc("GET /api/v1/weekly-review/settings", svc.settingsRoute)
	mux.HandleFunc("PUT /api/v1/weekly-review/settings", svc.putSettingsRoute)
	mux.HandleFunc("POST /api/v1/weekly-review/settings/preview", svc.previewSettingsRoute)
	return http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
		select {
		case <-svc.ready:
		default:
			failure(out, req, http.StatusServiceUnavailable, "unavailable")
			return
		}
		if !allowedCaller(req) {
			failure(out, req, http.StatusForbidden, "forbidden")
			return
		}
		mux.ServeHTTP(out, req)
	})
}

func rpcCode(err error) string {
	var rpc *ext.Error
	if errors.As(err, &rpc) {
		return rpc.Code
	}
	return ""
}

func (svc *service) activity(ctx context.Context, selector wire.ActivityReadParamsSelector, from, to time.Time) (wire.ActivityReadResult, error) {
	result, err := svc.hub.ActivityRead(ctx, wire.ActivityReadParams{Selector: selector, From: from, To: to})
	if rpcCode(err) == "kb_disabled" {
		return wire.ActivityReadResult{}, nil
	}
	return result, err
}

func (svc *service) assistantName(ctx context.Context) string {
	var style wire.StyleResolution
	_ = svc.hub.Call(ctx, "style.resolve", wire.StylePlace{Surface: wire.StyleSurfaceBriefing, Audience: wire.StyleAudienceOwner}, &style)
	return style.AssistantName
}

func (svc *service) summarize(ctx context.Context, label, system string, input []byte, tokens int, timeout time.Duration) (string, error) {
	result, err := svc.hub.ModelComplete(ctx, wire.ModelCompleteParams{System: system, Messages: []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: string(input)}}, MaxTokens: tokens, TimeoutSeconds: int(timeout.Seconds()), Label: label})
	return result.Text, err
}
