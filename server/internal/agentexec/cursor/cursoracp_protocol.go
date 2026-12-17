package cursor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentjson"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	cursorACPRuntimeID = "cursor-acp"

	// RPC error codes returned by cursor-acp to the Node so the Node can decide
	// whether to fall back to terminal mode or surface a direct refusal.
	codeCursorACPUnavailable     = "cursor_acp_unavailable"
	codeCursorACPHandshakeFailed = "cursor_acp_handshake_failed"
	codeCursorACPAuthRequired    = "cursor_acp_auth_required"
	codeCursorACPOpenElsewhere   = "session_open_elsewhere"

	cursorACPProtocolVersion = 1
	cursorACPMaxLineBytes    = 16 << 20 // 16 MiB: available_commands_update and tool outputs can be large
	cursorACPStopGrace       = 2 * time.Second
	cursorACPTailBytes       = 8 << 10
)

var (
	errCursorACPUnavailable     = errors.New("cursor-agent acp subcommand unavailable")
	errCursorACPHandshakeFailed = errors.New("cursor-agent acp handshake failed")
	errCursorACPAuthRequired    = errors.New("cursor-agent authentication required; run 'cursor-agent login'")

	// cursorACPBins overrides the executable lookup in tests.
	cursorACPCommand = defaultCursorACPCommand
)

func defaultCursorACPCommand(ctx context.Context, model string) (*exec.Cmd, error) {
	bin := findCursorAgentExecutable()
	if bin == "" {
		return nil, fmt.Errorf("%w: cursor-agent executable not found on PATH", errCursorACPUnavailable)
	}
	args := make([]string, 0, 3)
	if m := strings.TrimSpace(model); m != "" {
		args = append(args, "--model", m)
	}
	args = append(args, "acp")
	return exec.CommandContext(ctx, bin, args...), nil
}

func findCursorAgentExecutable() string {
	for _, envKey := range []string{"PERSONA_CURSOR_BIN", "CURSOR_AGENT_BIN"} {
		if p := strings.TrimSpace(os.Getenv(envKey)); p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
				return p
			}
			if looked, err := exec.LookPath(p); err == nil {
				return looked
			}
		}
	}
	bin := cursorProgram
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	home := userHome()
	for _, dir := range []string{
		filepath.Join(home, ".local", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
	} {
		cand := filepath.Join(dir, bin)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
			return cand
		}
	}
	return ""
}

func cursorACPEnv(base []string) []string {
	return cursorACPEnvWithExtras(base, nil)
}

func cursorACPEnvWithExtras(base []string, extras map[string]string) []string {
	if base == nil {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+len(extras))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "HERDR_PANE_ID", "HC_TERMINAL_ID", "TMUX_PANE":
			continue
		}
		if len(extras) > 0 {
			if _, override := extras[k]; override {
				continue
			}
		}
		out = append(out, kv)
	}
	if len(extras) > 0 {
		keys := make([]string, 0, len(extras))
		for k, v := range extras {
			if k != "" && v != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, k+"="+extras[k])
		}
	}
	return out
}

type acpRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type acpRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *acpRPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

func isACPAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errCursorACPAuthRequired) {
		return true
	}
	var re *acpRPCError
	if errors.As(err, &re) {
		if re.Code == -32000 {
			return true
		}
		low := strings.ToLower(re.Message)
		if strings.Contains(low, "authentication required") || strings.Contains(low, "cursor-agent login") || strings.Contains(low, "not authenticated") {
			return true
		}
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "authentication required") || strings.Contains(low, "cursor-agent login")
}

type acpInitializeResult struct {
	ProtocolVersion   int             `json:"protocolVersion"`
	AgentInfo         acpAgentInfo    `json:"agentInfo"`
	AgentCapabilities json.RawMessage `json:"agentCapabilities"`
}

type acpAgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type acpSessionNewResult struct {
	SessionID     string            `json:"sessionId"`
	Modes         *acpModesState    `json:"modes,omitempty"`
	Models        *acpModelsState   `json:"models,omitempty"`
	ConfigOptions []acpConfigOption `json:"configOptions,omitempty"`
}

type acpSessionLoadResult struct {
	Modes         *acpModesState    `json:"modes,omitempty"`
	Models        *acpModelsState   `json:"models,omitempty"`
	ConfigOptions []acpConfigOption `json:"configOptions,omitempty"`
}

type acpModesState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []acpModeInfo `json:"availableModes,omitempty"`
}

type acpModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type acpModelsState struct {
	CurrentModelID  string         `json:"currentModelId"`
	AvailableModels []acpModelInfo `json:"availableModels,omitempty"`
}

type acpModelInfo struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type acpConfigOption struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Category     string                 `json:"category"`
	Type         string                 `json:"type"`
	CurrentValue string                 `json:"currentValue"`
	Options      []acpConfigOptionValue `json:"options,omitempty"`
}

type acpConfigOptionValue struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

type acpPromptResult struct {
	StopReason string `json:"stopReason"`
}

type acpSessionUpdateParams struct {
	SessionID string           `json:"sessionId"`
	Update    acpSessionUpdate `json:"update"`
}

type acpSessionUpdate struct {
	SessionUpdate string            `json:"sessionUpdate"`
	Content       json.RawMessage   `json:"content,omitempty"`
	ToolCallID    string            `json:"toolCallId,omitempty"`
	Title         string            `json:"title,omitempty"`
	Kind          string            `json:"kind,omitempty"`
	Status        string            `json:"status,omitempty"`
	RawInput      json.RawMessage   `json:"rawInput,omitempty"`
	RawOutput     json.RawMessage   `json:"rawOutput,omitempty"`
	Locations     []acpLocation     `json:"locations,omitempty"`
	Entries       []acpPlanEntry    `json:"entries,omitempty"`
	CurrentModeID string            `json:"currentModeId,omitempty"`
	ConfigOptions []acpConfigOption `json:"configOptions,omitempty"`
}

type acpContentBlock struct {
	Type     string           `json:"type"`
	Text     string           `json:"text,omitempty"`
	Data     string           `json:"data,omitempty"`
	MimeType string           `json:"mimeType,omitempty"`
	Path     string           `json:"path,omitempty"`
	OldText  *string          `json:"oldText,omitempty"`
	NewText  string           `json:"newText,omitempty"`
	Content  *acpContentBlock `json:"content,omitempty"`
}

type acpLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

type acpPlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status,omitempty"`
}

type acpRequestPermissionParams struct {
	SessionID string                `json:"sessionId"`
	ToolCall  acpPermissionToolCall `json:"toolCall"`
	Options   []acpPermissionOption `json:"options"`
}

type acpPermissionToolCall struct {
	ToolCallID string            `json:"toolCallId"`
	Title      string            `json:"title"`
	Kind       string            `json:"kind"`
	Status     string            `json:"status"`
	RawInput   json.RawMessage   `json:"rawInput,omitempty"`
	Locations  []acpLocation     `json:"locations,omitempty"`
	Content    []acpContentBlock `json:"content,omitempty"`
}

type acpPermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type acpAskQuestionParams struct {
	ToolCallID string           `json:"toolCallId"`
	Title      string           `json:"title"`
	Questions  []acpAskQuestion `json:"questions"`
}

type acpAskQuestion struct {
	ID            string                 `json:"id"`
	Prompt        string                 `json:"prompt"`
	Options       []acpAskQuestionOption `json:"options"`
	AllowMultiple bool                   `json:"allowMultiple"`
}

type acpAskQuestionOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type acpCreatePlanParams struct {
	ToolCallID string         `json:"toolCallId"`
	Name       string         `json:"name"`
	Overview   string         `json:"overview"`
	Plan       string         `json:"plan"`
	Todos      []acpPlanTodo  `json:"todos,omitempty"`
	IsProject  bool           `json:"isProject,omitempty"`
	Phases     []acpPlanPhase `json:"phases,omitempty"`
}

type acpPlanTodo struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

type acpPlanPhase struct {
	Name  string        `json:"name"`
	Todos []acpPlanTodo `json:"todos,omitempty"`
}

type cursorACPProc struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stdin  io.WriteCloser
	pid    int

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendMu   sync.Mutex
	pending  map[int64]chan acpRPCMessage
	closed   bool
	closeErr error

	stderrMu   sync.Mutex
	stderrBuf  bytes.Buffer
	stderrDone chan struct{}

	onNotify  func(method string, params json.RawMessage)
	onRequest func(ctx context.Context, method string, params json.RawMessage) (any, *acpRPCError)
	onExit    func(err error)

	done chan struct{}
}

func startCursorACPProc(
	parent context.Context,
	cwd, model, version string,
	extraEnv map[string]string,
	onNotify func(method string, params json.RawMessage),
	onRequest func(ctx context.Context, method string, params json.RawMessage) (any, *acpRPCError),
	onExit func(err error),
) (*cursorACPProc, acpInitializeResult, error) {
	procCtx, cancel := context.WithCancel(context.Background())
	cmd, err := cursorACPCommand(procCtx, model)
	if err != nil {
		cancel()
		return nil, acpInitializeResult{}, err
	}
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = cursorACPEnvWithExtras(cmd.Env, extraEnv)
	cmd.SysProcAttr = osproc.GroupAttr()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, acpInitializeResult{}, fmt.Errorf("%w: stdin pipe: %v", errCursorACPHandshakeFailed, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		return nil, acpInitializeResult{}, fmt.Errorf("%w: stdout pipe: %v", errCursorACPHandshakeFailed, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		cancel()
		return nil, acpInitializeResult{}, fmt.Errorf("%w: stderr pipe: %v", errCursorACPHandshakeFailed, err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cancel()
		if errors.Is(err, exec.ErrNotFound) || os.IsNotExist(err) {
			return nil, acpInitializeResult{}, fmt.Errorf("%w: %v", errCursorACPUnavailable, err)
		}
		return nil, acpInitializeResult{}, fmt.Errorf("%w: start: %v", errCursorACPHandshakeFailed, err)
	}

	p := &cursorACPProc{
		cmd:        cmd,
		cancel:     cancel,
		stdin:      stdin,
		pid:        cmd.Process.Pid,
		pending:    make(map[int64]chan acpRPCMessage),
		onNotify:   onNotify,
		onRequest:  onRequest,
		onExit:     onExit,
		stderrDone: make(chan struct{}),
		done:       make(chan struct{}),
	}

	go p.readStderr(stderr)
	go p.readLoop(procCtx, stdout)

	initCtx := parent
	if _, hasDeadline := parent.Deadline(); !hasDeadline {
		var initCancel context.CancelFunc
		initCtx, initCancel = context.WithTimeout(parent, 15*time.Second)
		defer initCancel()
	}
	var initRes acpInitializeResult
	initParams := agentjson.Object{
		"protocolVersion": cursorACPProtocolVersion,
		"clientInfo": agentjson.Object{
			"name":    "persona",
			"version": version,
		},
		"clientCapabilities": agentjson.Object{
			"_meta": agentjson.Object{
				"parameterizedModelPicker": true,
			},
		},
	}
	if err := p.Call(initCtx, "initialize", initParams, &initRes); err != nil {
		p.Close()
		select {
		case <-p.stderrDone:
		case <-time.After(150 * time.Millisecond):
		}
		tail := p.stderrTail()
		if isACPAuthError(err) {
			return nil, acpInitializeResult{}, fmt.Errorf("%w: %v", errCursorACPAuthRequired, err)
		}
		if isUnknownACPSubcommand(tail) {
			return nil, acpInitializeResult{}, fmt.Errorf("%w: %s", errCursorACPUnavailable, tail)
		}
		if tail != "" {
			return nil, acpInitializeResult{}, fmt.Errorf("%w: %v (%s)", errCursorACPHandshakeFailed, err, tail)
		}
		return nil, acpInitializeResult{}, fmt.Errorf("%w: %v", errCursorACPHandshakeFailed, err)
	}
	return p, initRes, nil
}

func isUnknownACPSubcommand(stderr string) bool {
	low := strings.ToLower(stderr)
	return strings.Contains(low, "unknown command") ||
		strings.Contains(low, "unknown subcommand") ||
		strings.Contains(low, "unrecognized command") ||
		strings.Contains(low, "too many arguments")
}

func (p *cursorACPProc) readStderr(r io.Reader) {
	defer close(p.stderrDone)
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			p.stderrMu.Lock()
			if p.stderrBuf.Len()+n > cursorACPTailBytes {
				keep := max(cursorACPTailBytes-n, 0)
				cur := p.stderrBuf.Bytes()
				if keep < len(cur) {
					cur = cur[len(cur)-keep:]
				}
				var next bytes.Buffer
				next.Write(cur)
				p.stderrBuf = next
			}
			p.stderrBuf.Write(buf[:n])
			p.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (p *cursorACPProc) stderrTail() string {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()
	return strings.TrimSpace(p.stderrBuf.String())
}

func (p *cursorACPProc) readLoop(ctx context.Context, stdout io.Reader) {
	defer close(p.done)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), cursorACPMaxLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var msg acpRPCMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null" {
			// Incoming server -> client request: handle in its own goroutine so
			// permission/question/plan waits never block reading session/update events.
			go p.handleRequest(ctx, msg)
			continue
		}
		if msg.Method != "" {
			if p.onNotify != nil {
				p.onNotify(msg.Method, msg.Params)
			}
			continue
		}
		if len(msg.ID) > 0 {
			var id int64
			if json.Unmarshal(msg.ID, &id) == nil {
				p.pendMu.Lock()
				ch := p.pending[id]
				delete(p.pending, id)
				p.pendMu.Unlock()
				if ch != nil {
					ch <- msg
				}
			}
		}
	}
	<-p.stderrDone
	waitErr := p.cmd.Wait()
	scanErr := sc.Err()
	exitErr := waitErr
	if exitErr == nil {
		exitErr = scanErr
	}
	if exitErr == nil {
		exitErr = io.EOF
	}
	p.pendMu.Lock()
	p.closed = true
	p.closeErr = exitErr
	for id, ch := range p.pending {
		delete(p.pending, id)
		close(ch)
	}
	p.pendMu.Unlock()
	if p.onExit != nil {
		p.onExit(exitErr)
	}
}

func (p *cursorACPProc) handleRequest(ctx context.Context, msg acpRPCMessage) {
	if p.onRequest == nil {
		_ = p.writeMessage(acpRPCMessage{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error:   &acpRPCError{Code: -32601, Message: "Method not found: " + msg.Method},
		})
		return
	}
	res, rpcErr := p.onRequest(ctx, msg.Method, msg.Params)
	resp := acpRPCMessage{
		JSONRPC: "2.0",
		ID:      msg.ID,
	}
	if rpcErr != nil {
		resp.Error = rpcErr
	} else {
		raw, err := json.Marshal(res)
		if err != nil {
			resp.Error = &acpRPCError{Code: -32603, Message: err.Error()}
		} else {
			resp.Result = raw
		}
	}
	_ = p.writeMessage(resp)
}

func (p *cursorACPProc) writeMessage(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(raw)
	return err
}

func (p *cursorACPProc) Call(ctx context.Context, method string, params any, out any) error {
	if p == nil {
		return errors.New("acp process unavailable")
	}
	id := p.nextID.Add(1)
	ch := make(chan acpRPCMessage, 1)
	p.pendMu.Lock()
	if p.closed {
		err := p.closeErr
		p.pendMu.Unlock()
		return fmt.Errorf("acp process closed: %w", err)
	}
	p.pending[id] = ch
	p.pendMu.Unlock()

	req := agentjson.Object{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if err := p.writeMessage(req); err != nil {
		p.pendMu.Lock()
		delete(p.pending, id)
		p.pendMu.Unlock()
		return err
	}

	select {
	case msg, ok := <-ch:
		if !ok {
			p.pendMu.Lock()
			err := p.closeErr
			p.pendMu.Unlock()
			return fmt.Errorf("acp process exited during %s: %w", method, err)
		}
		if msg.Error != nil {
			return msg.Error
		}
		if out != nil && len(msg.Result) > 0 {
			return json.Unmarshal(msg.Result, out)
		}
		return nil
	case <-ctx.Done():
		p.pendMu.Lock()
		delete(p.pending, id)
		p.pendMu.Unlock()
		return ctx.Err()
	}
}

func (p *cursorACPProc) Notify(method string, params any) error {
	if p == nil {
		return errors.New("acp process unavailable")
	}
	return p.writeMessage(agentjson.Object{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (p *cursorACPProc) Alive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *cursorACPProc) Close() {
	if p == nil {
		return
	}
	_ = p.stdin.Close()
	select {
	case <-p.done:
		p.cancel()
		return
	case <-time.After(300 * time.Millisecond):
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = osproc.StopGroup(p.cmd.Process.Pid, false)
	}
	select {
	case <-p.done:
		p.cancel()
		return
	case <-time.After(cursorACPStopGrace):
	}
	p.cancel()
	if p.cmd != nil && p.cmd.Process != nil {
		_ = osproc.StopGroup(p.cmd.Process.Pid, true)
	}
	<-p.done
}
