package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/dispatchlimit"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	a2aSubmitted = "submitted"
	a2aWorking   = "working"
	a2aInput     = "input_required"
	a2aAuth      = "auth_required"
	a2aComplete  = "completed"
	a2aFailed    = "failed"
	a2aCanceled  = "canceled"
	a2aQueued    = relaypriority.A2AQueued
	a2aSending   = relaypriority.A2ASending
	a2aDelivered = relaypriority.A2ADelivered
	a2aUncertain = relaypriority.A2AUncertain
	a2aExpired   = "unconfirmed"
	a2aDiscarded = "discarded"
	a2aMaxText   = 12000
	a2aMaxEvents = 96
)

var (
	errA2AUnavailable    = errors.New("A2A is unavailable for this session")
	errA2ANotFound       = errors.New("A2A task not found")
	errA2AConflict       = errors.New("A2A task changed, retry with the same message_id")
	errA2ACancel         = errors.New("the A2A task cannot be canceled while its turn may be running")
	errA2AInvalid        = errors.New("invalid A2A request")
	errA2ADuplicate      = errors.New("message_id already identifies a different A2A message")
	errA2ATrackDir       = fmt.Errorf("%w: an assistant or space root folder cannot host an A2A Agent; choose a project folder or a subdirectory under the space's work directory for cwd", errA2AUnavailable)
	errA2ALaunchDisabled = fmt.Errorf("%w: starting new A2A subagent sessions is disabled by configuration", errA2AUnavailable)
)

type a2aStore interface {
	A2ACreate(context.Context, db.A2ARow) (*db.A2ARow, error)
	A2ARequest(context.Context, string, string) (*db.A2ARow, error)
	A2AGet(context.Context, string) (*db.A2ARow, error)
	A2AList(context.Context, string, string, string, string, string, string, bool, *time.Time, int) ([]db.A2ARow, error)
	A2ACount(context.Context, string, string, string, string, string, *time.Time) (int, error)
	A2AUpdate(context.Context, *db.A2ARow, time.Time, *time.Time) (bool, error)
	A2AClaim(context.Context, int) ([]db.A2ARow, error)
	A2AReady(context.Context, string, string) error
	A2ADispatches(context.Context, string, string, string, time.Time) ([]db.A2ARow, error)
	A2ALaunchesForTargets(context.Context, string, []string) ([]db.A2ARow, error)
}

type a2aRef = assistantwire.A2AEndpoint

type a2aCaller struct {
	Ref   a2aRef
	Owner string
}

type a2aEvent = assistantwire.A2AEvent

type a2aSendMeta struct {
	Priority        string `json:"personaPriority,omitempty"`
	OwnerAuthorized bool   `json:"personaOwnerAuthorized,omitempty"`
	Interrupt       bool   `json:"personaInterrupt,omitempty"`
}

type a2aSendOpts struct {
	Priority        string
	OwnerAuthorized bool
	Interrupt       bool
}

type a2aBody struct {
	Wake              bool       `json:"wake"`
	Events            []a2aEvent `json:"events"`
	Launch            *a2aLaunch `json:"launch,omitempty"`
	Disconnected      bool       `json:"disconnected,omitempty"`
	TargetClosed      bool       `json:"target_closed,omitempty"`
	Hop               int        `json:"hop,omitempty"`
	HopAnswer         bool       `json:"hop_answer,omitempty"`
	Priority          string     `json:"priority,omitempty"`
	OwnerAuthorized   bool       `json:"owner_authorized,omitempty"`
	Interrupt         bool       `json:"interrupt,omitempty"`
	PriorityQueue     bool       `json:"priority_queue,omitempty"`
	UrgentInterrupt   bool       `json:"urgent_interrupt,omitempty"`
	QueueAlertMinutes int        `json:"queue_alert_minutes,omitempty"`
	QueueAlerted      bool       `json:"queue_alerted,omitempty"`
	QueueAlertSeq     int        `json:"queue_alert_seq,omitempty"`
	PreemptedAt       time.Time  `json:"preempted_at,omitzero"`
	// AuthStale fingerprints the turn end and reply seen before an approval; that reply must not complete the task.
	AuthStale string `json:"auth_stale,omitempty"`
	// AuthClearAt is when the stale reply was first observed without the card, allowing resume before explicit failure.
	AuthClearAt time.Time `json:"auth_clear_at,omitzero"`
	// AuthInteractions are the permission/question cards whose resolution may resume this task. Empty means legacy or
	// unattributed cards: their pending state is conservatively followed at session scope.
	AuthInteractions []string `json:"auth_interactions,omitempty"`
	// AuthCardsCaptured prevents later unrelated-turn cards from joining this auth episode.
	AuthCardsCaptured bool `json:"auth_cards_captured,omitempty"`
}

type a2aLaunch struct {
	ReadRequest    json.RawMessage                   `json:"read_scopes,omitempty"`
	CWD            string                            `json:"cwd"`
	Worktree       string                            `json:"worktree,omitempty"`
	Launcher       string                            `json:"launcher,omitempty"`
	Runtime        string                            `json:"runtime,omitempty"`
	Channel        string                            `json:"channel,omitempty"`
	Model          string                            `json:"model,omitempty"`
	Effort         string                            `json:"effort,omitempty"`
	Speed          string                            `json:"speed,omitempty"`
	Capability     string                            `json:"capability,omitempty"`
	Tier           string                            `json:"tier,omitempty"` // the Agent preset the caller named; a retry by message_id names it too
	Resolved       *assistantwire.ResolvedLaunchWire `json:"resolved,omitempty"`
	PermissionMode string                            `json:"permission_mode,omitempty"`
	// CallerCeiling/Source capture the authority resolved in the originating request, including its live source
	// permission, before asynchronous delivery runs without that request context.
	CallerCeiling       string `json:"caller_ceiling,omitempty"`
	CallerCeilingSource string `json:"caller_ceiling_source,omitempty"`
	Pending             bool   `json:"pending"`
	Dispatch            bool   `json:"dispatch,omitempty"`
	Subagent            bool   `json:"subagent,omitempty"`
	Branch              string `json:"branch,omitempty"`
	Title               string `json:"title,omitempty"`
	PromptHash          string `json:"prompt_hash,omitempty"`
}

type a2aTask struct {
	db.A2ARow
	a2aBody
}

func (t a2aTask) target() a2aRef { return a2aRef{t.TargetMachine, t.TargetSession} }
func (t a2aTask) source() a2aRef { return a2aRef{t.SourceMachine, t.SourceSession} }

func (t a2aTask) participant(c a2aCaller) bool {
	return t.Owner == c.Owner || c.Ref != (a2aRef{}) && t.target() == c.Ref
}

func (t *a2aTask) append(e a2aEvent) {
	t.Events = relaypriority.WithEvent(t.Events, e, time.Now().UTC())
	if e.State != "" {
		t.State = e.State
	}
}

func decodeA2A(row *db.A2ARow, err error) (*a2aTask, error) {
	if row == nil || err != nil {
		return nil, err
	}
	t := &a2aTask{A2ARow: *row}
	if err := json.Unmarshal(row.Body, &t.a2aBody); err != nil {
		return nil, err
	}
	return t, nil
}

func (s *Service) a2aConfig(ctx context.Context) assistantwire.A2AConfig {
	cfg := s.hello(ctx)
	if cfg.Assistant.Standby {
		return assistantwire.A2AConfig{Machines: []string{}}
	}
	return cfg.Agents.A2A
}

func (s *Service) a2aStore() (a2aStore, error) {
	st, ok := s.store().(a2aStore)
	if !ok || st == nil {
		return nil, errA2AUnavailable
	}
	return st, nil
}

func (s *Service) a2aMachineAllowed(ctx context.Context, cfg assistantwire.A2AConfig, machine string) bool {
	if machine == "" || cfg.Machines != nil && !slices.Contains(cfg.Machines, machine) ||
		s.machinePending(ctx, machine) {
		return false
	}
	if s.devs != nil {
		return s.devs.Has(machine)
	}
	dev, ok := s.machineByName(ctx, machine)
	return ok && dev.ID == machine
}

// dispatchRetry: messageID names a dispatch this Agent asked for already (admitDispatchA2A answers it and matches the
// tier it named then), so its tier is not resolved again.
func (s *Service) dispatchRetry(ctx context.Context, from a2aRef, messageID string) bool {
	if messageID == "" {
		return false
	}
	st, err := s.a2aStore()
	if err != nil {
		return false
	}
	row, err := st.A2ARequest(ctx, a2aSessionCaller(from).Owner, messageID)
	return err == nil && row != nil
}

// Persona binds callers to Node-attested sessions and keeps discovery and delivery
// within the owning manager's confirmed computers. Peer discovery and unsolicited
// peer sends exclude subagents; A2A-launched subagents remain eligible as the target
// endpoint of their own launch task (a2aTaskEndpointAllowed / a2aToolAllowed).
func (s *Service) a2aAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	return s.a2aEndpointAllowed(ctx, cfg, ref, false)
}

func (s *Service) a2aEndpointAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef, allowSubagent bool) bool {
	if ref.Session == "" || !s.a2aMachineAllowed(ctx, cfg, ref.Machine) || s.conversationAvailable(ctx, ref.Machine, ref.Session) != nil {
		return false
	}
	if machine := s.logicalExecutionMachine(ctx, ref.Machine, ref.Session); machine != ref.Machine && !s.a2aMachineAllowed(ctx, cfg, machine) {
		return false
	}
	if !allowSubagent && s.isA2ASubagent(ctx, ref) {
		return false
	}
	if row, ok := s.nodeSession(ref.Machine, ref.Session); ok {
		visible := relaypriority.A2ADiscoverable(row)
		if allowSubagent {
			visible = relaypriority.A2AEndpointVisible(row)
		}
		if !visible || s.hiddenByDirectory(ref.Machine, row) {
			return false
		}
	}
	if row, ok, _ := s.archivedRow(ctx, ref.Machine, ref.Session); ok && row.Archived {
		return false
	}
	_, guest, err := s.guestOf(ctx, ref.Machine, ref.Session)
	return err == nil && !guest
}

// a2aTaskEndpointAllowed permits an A2A-launched subagent to act as the target endpoint
// of its own launch task, while keeping peer discovery closed to subagents.
func (s *Service) a2aTaskEndpointAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef, t *a2aTask) bool {
	allowSubagent := t != nil && t.Launch != nil && t.target() == ref
	return s.a2aEndpointAllowed(ctx, cfg, ref, allowSubagent)
}

// a2aToolAllowed checks whether ref may invoke A2A tools (peers and A2A-launched subagents reporting or reading their
// own task).
func (s *Service) a2aToolAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	return s.a2aEndpointAllowed(ctx, cfg, ref, s.isA2ASubagent(ctx, ref))
}

// a2aSessionRow is ref as its computer lists it (the node's cached row, else asked), with the hub's Assistant flag
// (a2aDecorated). A conversation calling its own tools before its computer has listed it (its first turn) uses the
// directory its node attested with the call (callerCwd).
func (s *Service) a2aSessionRow(ctx context.Context, ref a2aRef) (proto.Session, bool) {
	if row, ok := s.nodeSession(ref.Machine, ref.Session); ok {
		return s.a2aDecorated(row), true
	}
	if row, ok := s.session(ctx, ref.Machine, ref.Session); ok {
		return s.a2aDecorated(row), true
	}
	if cwd := s.callerCwd(ctx, ref.Machine, ref.Session); cwd != "" {
		return s.a2aDecorated(proto.Session{SessionID: ref.Session, MachineID: ref.Machine, Cwd: cwd}), true
	}
	return proto.Session{}, false
}

// a2aDecorated is row with the Assistant flag the hub's own lists carry (isAssistantRow): a node lists only the
// directory, so its rows say Assistant=false for every assistant conversation, a space's included.
func (s *Service) a2aDecorated(row proto.Session) proto.Session {
	if !row.LogicalPlaceholder {
		row.Assistant = s.isAssistantRow(row)
	}
	return row
}

// a2aSpaceOf returns ref's space slug ("" for main/ordinary sessions).
func (s *Service) a2aSpaceOf(ctx context.Context, ref a2aRef) string {
	if ref.Session == "" {
		return ""
	}
	if row, ok := s.a2aSessionRow(ctx, ref); ok && runSpace(row) != "" {
		return runSpace(row)
	}
	sp, _ := s.selfSpace(ctx, ref.Session)
	return sp
}

func (s *Service) a2aTargetHiddenByPrivacy(ctx context.Context, from, to a2aRef) bool {
	targetSpace := s.a2aSpaceOf(ctx, to)
	return targetSpace != "" && targetSpace != s.a2aSpaceOf(ctx, from) && s.trackPolicy(ctx, targetSpace).DenyMainRead
}

func a2aTaskSendable(session proto.Session, t *a2aTask, to a2aRef) bool {
	if t != nil && t.Launch != nil && t.target() == to {
		return relaypriority.A2AEndpointSendable(session)
	}
	return relaypriority.A2ASendable(session)
}

func (s *Service) a2aSession(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) (proto.Session, error) {
	if !s.a2aAllowed(ctx, cfg, ref) {
		return proto.Session{}, s.a2aEndpointRefusal(ctx, cfg, ref)
	}
	list, err := s.sessions(ctx, ref.Machine)
	for _, sess := range list {
		sess = s.a2aDecorated(sess)
		if sess.SessionID != ref.Session {
			continue
		}
		if relaypriority.A2ASendable(sess) {
			return sess, nil
		}
		if !sess.IsSubagent && (runSpace(sess) == "" || !s.trackPolicy(ctx, runSpace(sess)).DenyMainRead) && !sess.HiddenByDirectory() && !s.hiddenByDirectory(ref.Machine, sess) {
			if sess.IsDeleted() {
				return proto.Session{}, fmt.Errorf("%w: the receiving session was deleted", errA2AUnavailable)
			}
			if sess.Archived {
				return proto.Session{}, fmt.Errorf("%w: the receiving session is archived", errA2AUnavailable)
			}
		}
		return proto.Session{}, errA2ANotFound
	}
	if errors.Is(err, apierr.ErrOffline) {
		return proto.Session{}, fmt.Errorf("%w: the receiving computer is offline", errA2AUnavailable)
	}
	return proto.Session{}, errA2ANotFound
}

func (s *Service) a2aSessionsOn(ctx context.Context, machine string) []proto.Session {
	list, _ := s.sessions(ctx, machine)
	for i := range list {
		list[i] = s.a2aDecorated(list[i])
	}
	return list
}

func (s *Service) a2aSave(ctx context.Context, st a2aStore, t *a2aTask) error {
	raw, err := json.Marshal(t.a2aBody)
	if err != nil {
		return err
	}
	t.Body = raw
	next := relaypriority.A2ANextCheck(
		t.State == a2aQueued, relaypriority.A2ATerminal(t.State),
		slices.ContainsFunc(t.Events, a2aActiveDelivery),
		slices.ContainsFunc(t.Events, func(e a2aEvent) bool { return e.Kind != "message" && a2aActiveDelivery(e) }),
		t.UrgentInterrupt && t.Interrupt && relaypriority.IsUrgent(t.Priority, t.OwnerAuthorized) && t.PreemptedAt.IsZero(),
		!t.QueueAlerted && t.Wake && t.SourceSession != "",
		t.Created, time.Now(), t.QueueAlertMinutes,
	)
	status := t.Created
	for i := len(t.Events) - 1; i >= 0; i-- {
		if t.Events[i].State != "" {
			status = t.Events[i].At
			break
		}
	}
	ok, err := st.A2AUpdate(ctx, &t.A2ARow, status, next)
	if err != nil {
		return err
	}
	if !ok {
		return errA2AConflict
	}
	if relaypriority.A2ATerminal(t.State) || t.State == a2aInput || t.State == a2aAuth {
		s.a2aSignal()
	}
	return nil
}

func a2aActiveDelivery(e a2aEvent) bool {
	return e.Delivery == a2aQueued || e.Delivery == a2aSending || e.Delivery == a2aUncertain
}

// a2aEarlierDeliveryPending is the A2A receipt seq gate (C): a later event waits while an earlier same-task event is queued/sending.
func a2aEarlierDeliveryPending(t *a2aTask, i int) bool {
	return relaypriority.EarlierPending(t.Events, i)
}

func (s *Service) a2aValidateSendOpts(ctx context.Context, c a2aCaller, opts a2aSendOpts) (a2aSendOpts, error) {
	callerIsMain := c.Ref.Session != "" && c.Ref.Session == s.settings(ctx).Main
	callerIsOwnerDevice := strings.HasPrefix(c.Owner, "device:")
	norm, err := relaypriority.ValidateA2A(opts.Priority, opts.OwnerAuthorized, opts.Interrupt, callerIsMain, callerIsOwnerDevice)
	if err != nil {
		return a2aSendOpts{}, fmt.Errorf("%w: %v", errA2AInvalid, err)
	}
	opts.Priority = norm
	return opts, nil
}

func validateA2ALaunchTarget(s *Service, ctx context.Context, cfg assistantwire.A2AConfig, caller, to a2aRef, contextID string, launch *a2aLaunch) (Device, error) {
	if caller.Session == "" || to.Session != "" || contextID != "" {
		return Device{}, errA2AInvalid
	}
	dev, ok := s.machineByName(ctx, to.Machine)
	callerSpace := s.a2aSpaceOf(ctx, caller)
	autoSpaceWorkdir := false
	if launch.CWD == "" && ok && callerSpace != "" && callerSpace != SpaceHealth && !s.trackPolicy(ctx, callerSpace).DenyMainRead {
		if track, tracked := s.spaceTrack(ctx, callerSpace); tracked {
			track.Config = spaceprofileadapt.WithDefaultWorkdirRoot(track.Config)
			launch.CWD = spacework.SpaceWorkdir(spacework.SpaceDir(dev.DataDir, dev.Home, track.DirName), track.Config.WorkDirRoot, "")
			autoSpaceWorkdir = launch.CWD != ""
		}
	}
	cwd, perm, err := relaypriority.ValidateA2ALaunchParams(caller.Session, to.Machine, to.Session, contextID, launch.CWD, launch.PermissionMode, dev.ID, dev.Home, ok && s.a2aMachineAllowed(ctx, cfg, to.Machine), errA2AInvalid, errA2AUnavailable)
	if err != nil {
		return Device{}, err
	}
	launch.CWD, launch.PermissionMode, launch.Subagent = spacework.NormalizeCwd(cwd, dev.Home), perm, true
	if callerSpace != "" {
		cat := workdirCatalog(dev, s.tracks(ctx))
		_, verdict := cat.JudgeWorkdirForCaller(launch.CWD, callerSpace)
		if verdict.Rejected() {
			return Device{}, errA2ATrackDir
		}
	}
	if s.agentWorkdirBlocked(ctx, dev, launch.CWD) {
		return Device{}, errA2ATrackDir
	}
	if autoSpaceWorkdir {
		if err := s.ensureSpaceWorkdir(ctx, dev, callerSpace, launch.CWD); err != nil {
			return Device{}, err
		}
	}
	return dev, nil
}

// ensureSpaceWorkdir creates an omitted A2A target below the Space through the node's managed Space-workspace
// operation, which makes it 0700 and rejects symbolic links. The isolated sibling cwd allocated by that operation is
// not used by A2A; the launch continues in the returned Space target directory.
func (s *Service) ensureSpaceWorkdir(ctx context.Context, dev Device, space, cwd string) error {
	track, _ := s.spaceTrack(ctx, space)
	if _, err := s.prepareSpace(ctx, dev.ID, space); err != nil {
		return fmt.Errorf("%w: %v", errA2AUnavailable, err)
	}
	spaceDir := spacework.SpaceDir(dev.DataDir, dev.Home, track.DirName)
	rel := strings.TrimPrefix(cwd, spaceDir+"/")
	if spaceDir == "" || rel == cwd || rel == "" || strings.HasPrefix(rel, "../") {
		return errA2ATrackDir
	}
	err := s.call(ctx, dev.ID, nodeproto.MethodWorkspaceSpacePrepare, nodeproto.SpaceWorkspaceRequest{
		TodoID: nodeproto.ScratchID("a2a_" + randomHex(12)), Slug: space, SpaceDir: spaceDir, TargetSubpath: rel,
	}, new(nodeproto.SpaceWorkspaceResult))
	if err != nil {
		return fmt.Errorf("%w: %v", errA2AUnavailable, err)
	}
	return nil
}

func (s *Service) a2aStart(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, to a2aRef, id, contextID, text string, wake bool, launch *a2aLaunch, sendOpts ...a2aSendOpts) (*a2aTask, error) {
	if !relaypriority.ValidA2AID(id) || !relaypriority.ValidA2AText(text) || contextID != "" && !relaypriority.ValidA2AID(contextID) {
		return nil, errA2AInvalid
	}
	var opts a2aSendOpts
	if len(sendOpts) > 0 {
		var err error
		if opts, err = s.a2aValidateSendOpts(ctx, c, sendOpts[0]); err != nil {
			return nil, err
		}
	}
	if launch != nil {
		if _, err := validateA2ALaunchTarget(s, ctx, cfg, c.Ref, to, contextID, launch); err != nil {
			return nil, err
		}
		// Check for an idempotent retry BEFORE validating current launch toggle or caller permission,
		// so a caller recovering from a lost launch reply is never blocked by later policy/mode changes.
		if old, err := decodeA2A(st.A2ARequest(ctx, c.Owner, id)); old != nil || err != nil {
			return a2aCheckRetry(old, err, to, contextID, text, wake, launch, opts)
		}
		if !cfg.LaunchAllowed() {
			return nil, errA2ALaunchDisabled
		}
		if launch.PermissionMode != "" {
			var err error
			if launch.PermissionMode, err = s.a2aLaunchPermissionMode(ctx, c.Ref, launch.PermissionMode); err != nil {
				return nil, err
			}
		}
		if launch.CallerCeiling == "" {
			launch.CallerCeiling, launch.CallerCeilingSource = s.callerCapabilityCeiling(ctx, c.Ref.Machine, c.Ref.Session)
		}
		to.Session = newStartSessionID()
		s.dispatch.admit.Lock()
		defer s.dispatch.admit.Unlock()
	}
	if to == c.Ref {
		return nil, errA2AInvalid
	}
	if launch == nil && s.a2aTargetHiddenByPrivacy(ctx, c.Ref, to) {
		return nil, errA2AUnavailable
	}
	if !s.a2aEndpointAllowed(ctx, cfg, to, launch != nil) {
		if launch == nil {
			return nil, s.a2aEndpointRefusal(ctx, cfg, to)
		}
		return nil, errA2AUnavailable
	}
	if old, err := decodeA2A(st.A2ARequest(ctx, c.Owner, id)); old != nil || err != nil {
		return a2aCheckRetry(old, err, to, contextID, text, wake, launch, opts)
	}
	var targetSess proto.Session
	if launch == nil {
		if c.Ref.Session != "" && !s.a2aAllowed(ctx, cfg, c.Ref) {
			return nil, errA2AUnavailable
		}
		var err error
		if targetSess, err = s.a2aSession(ctx, cfg, to); err != nil {
			if errors.Is(err, errA2ANotFound) && s.a2aTargetMachineOffline(ctx, to) {
				return nil, fmt.Errorf("%w: the receiving computer is offline", errA2AUnavailable)
			}
			return nil, err
		}
	} else if err := s.checkDispatchCapacity(ctx, c.Ref, time.Now(), dispatchlimit.SurfaceA2A); err != nil {
		return nil, err
	}
	if contextID == "" {
		contextID = randomHex(16)
	} else if rows, err := st.A2AList(ctx, c.Owner, to.Machine, to.Session, contextID, "", "", false, nil, 1); err != nil {
		return nil, err
	} else if len(rows) == 0 {
		return nil, errA2ANotFound
	}
	var initialReason string
	var disconnected, hopAnswer bool
	var hop int
	if launch == nil {
		now := s.a2aWakes.clock()
		var err error
		if hop, hopAnswer, err = s.a2aCheckHop(ctx, c.Ref, to); err != nil {
			return nil, err
		}
		probe := a2aTask{
			A2ARow:  db.A2ARow{Owner: c.Owner, TargetMachine: to.Machine, TargetSession: to.Session, SourceMachine: c.Ref.Machine, SourceSession: c.Ref.Session},
			a2aBody: a2aBody{Wake: wake, Priority: opts.Priority, OwnerAuthorized: opts.OwnerAuthorized, Interrupt: opts.Interrupt, UrgentInterrupt: cfg.UrgentInterruptEnabled()},
		}
		if initialReason, disconnected, err = s.a2aPlanDelivery(ctx, &probe, targetSess, now); err != nil {
			return nil, err
		}
	}
	alertMins := 0
	if d := cfg.QueueAlertAfter(); d > 0 && wake && c.Ref.Session != "" {
		alertMins = int(d / time.Minute)
	}
	t := a2aTask{A2ARow: db.A2ARow{ID: randomHex(16), Owner: c.Owner, Request: id, Context: contextID,
		TargetMachine: to.Machine, TargetSession: to.Session, SourceMachine: c.Ref.Machine, SourceSession: c.Ref.Session},
		a2aBody: a2aBody{Wake: wake, Launch: launch, Disconnected: disconnected, Hop: hop, HopAnswer: hopAnswer,
			Priority: opts.Priority, OwnerAuthorized: opts.OwnerAuthorized, Interrupt: opts.Interrupt,
			PriorityQueue: cfg.PriorityQueueEnabled(), UrgentInterrupt: cfg.UrgentInterruptEnabled(), QueueAlertMinutes: alertMins}}
	t.append(a2aEvent{ID: id, Kind: "message", Text: text, State: a2aSubmitted, Delivery: a2aQueued, DeliveryReason: initialReason})
	t.Body, _ = json.Marshal(t.a2aBody)
	created, err := decodeA2A(st.A2ACreate(ctx, t.A2ARow))
	out, err := a2aCheckRetry(created, err, to, contextID, text, wake, launch, opts)
	if err == nil && out != nil {
		if out.Launch != nil {
			s.recordA2ASubagent(out)
		} else if out.ID == t.ID {
			if hopAnswer {
				s.a2aConsumeHopAnswer(ctx, c.Ref.Session)
			}
			if out.Wake && c.Ref.Machine != "" && c.Ref.Session != "" && to.Session != "" {
				// Retiring the sender's pending agent_send wait avoids a duplicate turn-end wake
				// when an outside session replies directly through a2a_send (#16407).
				s.dismissAgentSendReplyTarget(to.Session, SessionRef{MachineID: c.Ref.Machine, SessionID: c.Ref.Session}, s.a2aWakes.clock())
			}
		}
	}
	return out, err
}

func a2aPermissionRank(mode string) (int, bool) { return relaypriority.PermissionRank(mode) }

func (s *Service) a2aLaunchPermissionMode(ctx context.Context, caller a2aRef, requested string) (string, error) {
	proof := devicewire.SourcePermissionFrom(ctx)
	mode, err := relaypriority.ResolveLaunchPermissionMode(requested, proof.Valid(), proof.Session, caller.Session, proof.Class, errA2AInvalid)
	if err != nil || mode == "plan" {
		return mode, err
	}
	if ceiling, source := s.callerCapabilityCeiling(ctx, caller.Machine, caller.Session); !dispatchcap.Covers(ceiling, dispatchcap.ModeRequiredCeiling(mode)) {
		why := launchadapt.CeilingSourceText(string(s.lang(ctx)), source).Text
		return "", fmt.Errorf("%w: %s", errA2AInvalid, i18n.T(s.lang(ctx), "assistant-execution.refusal_mode_exceeds_ceiling", i18n.Args{"requested": requested, "ceiling": ceiling, "source": why}))
	}
	return mode, nil
}

func a2aCheckRetry(t *a2aTask, err error, to a2aRef, contextID, text string, wake bool, launch *a2aLaunch, sendOpts ...a2aSendOpts) (*a2aTask, error) {
	if err != nil {
		return nil, err
	}
	if t == nil || len(t.Events) == 0 {
		return nil, errA2ANotFound
	}
	var opts a2aSendOpts
	if len(sendOpts) > 0 {
		opts = sendOpts[0]
	}
	targetMatches := t.target() == to && t.Launch == nil && launch == nil
	textMatches := t.Events[0].Text == text
	if t.Launch != nil && launch != nil {
		targetMatches = t.TargetMachine == to.Machine && t.Launch.CWD == launch.CWD && t.Launch.Launcher == launch.Launcher &&
			t.Launch.Runtime == launch.Runtime && t.Launch.Channel == launch.Channel && t.Launch.Model == launch.Model &&
			t.Launch.Effort == launch.Effort && t.Launch.Speed == launch.Speed && t.Launch.Capability == launch.Capability &&
			t.Launch.PermissionMode == launch.PermissionMode && t.Launch.Dispatch == launch.Dispatch && t.Launch.Branch == launch.Branch
		targetMatches = targetMatches && toolscope.SameRequest(t.Launch.ReadRequest, launch.ReadRequest) && t.Launch.Tier == launch.Tier // the tier as named, not what it resolved to
		if t.Launch.Dispatch {
			textMatches = t.Launch.PromptHash == launch.PromptHash
		}
	}
	if !targetMatches || contextID != "" && t.Context != contextID || !textMatches || t.Wake != wake ||
		t.Priority != opts.Priority || t.OwnerAuthorized != opts.OwnerAuthorized || t.Interrupt != opts.Interrupt {
		return nil, errA2ADuplicate
	}
	return t, nil
}

func (s *Service) a2aGet(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, id string) (*a2aTask, error) {
	t, err := decodeA2A(st.A2AGet(ctx, id))
	if err != nil {
		return nil, err
	}
	if t == nil || !t.participant(c) || !s.a2aTaskVisible(ctx, cfg, c, t) {
		return nil, errA2ANotFound
	}
	return t, nil
}

func (s *Service) a2aTaskVisible(ctx context.Context, cfg assistantwire.A2AConfig, c a2aCaller, t *a2aTask) bool {
	if !a2ahop.GroupVisible(t.Owner, c.Owner, t.Events) || t.SourceSession != "" && !s.a2aTaskEndpointAllowed(ctx, cfg, t.source(), t) {
		return false
	}
	return s.a2aTaskEndpointAllowed(ctx, cfg, t.target(), t) ||
		t.Owner == c.Owner && s.a2aMachineAllowed(ctx, cfg, t.TargetMachine) &&
			(t.TargetClosed || relaypriority.A2ATerminal(t.State) && s.a2aEndpointClosed(ctx, cfg, t.target()))
}

func (s *Service) a2aMutate(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, id string, change func(*a2aTask) (bool, error)) (*a2aTask, error) {
	for range 5 {
		t, err := s.a2aGet(ctx, st, cfg, c, id)
		if err != nil {
			return nil, err
		}
		changed, err := change(t)
		if err != nil || !changed {
			return t, err
		}
		if err = s.a2aSave(ctx, st, t); !errors.Is(err, errA2AConflict) {
			return t, err
		}
	}
	return nil, errA2AConflict
}

func a2aAppendOnce(t *a2aTask, ev a2aEvent) (bool, error) {
	for _, old := range t.Events {
		if old.ID == ev.ID {
			if old.Kind != ev.Kind || old.Text != ev.Text || old.State != ev.State {
				return false, errA2ADuplicate
			}
			return false, nil
		}
	}
	limit := a2aMaxEvents - 2
	if relaypriority.A2ATerminal(ev.State) {
		limit = a2aMaxEvents
	}
	if relaypriority.A2ATerminal(t.State) || len(t.Events) >= limit {
		return false, fmt.Errorf("%w: task is closed or its history is full", errA2AInvalid)
	}
	t.append(ev)
	return true, nil
}

func a2aReturn(t *a2aTask, ev a2aEvent) a2aEvent {
	if t.SourceSession != "" && t.Wake && ev.Kind == "status" {
		ev.Delivery = a2aQueued
	}
	return ev
}

func (s *Service) a2aContinueWithPlan(ctx context.Context, t *a2aTask, id, text string) (bool, error) {
	if !relaypriority.ValidA2AID(id) || !relaypriority.ValidA2AText(text) || slices.ContainsFunc(t.Events, func(e a2aEvent) bool { return e.ID == id }) || t.State != a2aInput {
		return a2aContinue(t, id, text)
	}
	var reason string
	var disconnected bool
	to := t.target()
	if s.a2aTargetMachineOffline(ctx, to) {
		reason, disconnected = a2aComputerOfflineWaitingReason, true
	} else if sess, ok, err := s.sessionNow(ctx, to.Machine, to.Session); err == nil && ok {
		var planErr error
		reason, disconnected, planErr = s.a2aPlanDelivery(ctx, t, s.a2aDecorated(sess), s.a2aWakes.clock())
		if planErr != nil {
			return false, planErr
		}
	} else if errors.Is(err, apierr.ErrOffline) {
		reason, disconnected = a2aComputerOfflineWaitingReason, true
	}
	changed, err := a2aContinue(t, id, text)
	if err != nil || !changed {
		return changed, err
	}
	if reason != "" {
		t.Events[len(t.Events)-1].DeliveryReason = reason
	}
	if disconnected {
		t.Disconnected = true
	}
	return true, nil
}

func a2aContinue(t *a2aTask, id, text string) (bool, error) {
	if !relaypriority.ValidA2AID(id) || !relaypriority.ValidA2AText(text) {
		return false, errA2AInvalid
	}
	ev := a2aEvent{ID: id, Kind: "message", Text: text, State: a2aSubmitted, Delivery: a2aQueued}
	if slices.ContainsFunc(t.Events, func(e a2aEvent) bool { return e.ID == id }) {
		return a2aAppendOnce(t, ev)
	}
	if t.State != a2aInput {
		if relaypriority.A2ATerminal(t.State) {
			return false, fmt.Errorf("%w: task is %s and not waiting for an answer; start a new task without task_id (optionally reusing context_id) to send a follow-up", errA2AInvalid, t.State)
		}
		return false, fmt.Errorf("%w: task is %s and not waiting for an answer", errA2AInvalid, t.State)
	}
	return a2aAppendOnce(t, ev)
}

func a2aCancel(t *a2aTask) (bool, error) {
	if t.State == a2aCanceled {
		return false, nil
	}
	if t.State == a2aInput {
		t.append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aCanceled})
		return true, nil
	}
	if t.State != a2aSubmitted && t.State != a2aQueued {
		return false, errA2ACancel
	}
	if e := relaypriority.LastRequest(t.Events); e != nil && e.Delivery == a2aQueued {
		e.Delivery = a2aDiscarded
		t.append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aCanceled})
		return true, nil
	}
	return false, errA2ACancel
}

// a2aCancelReleased marks a running or waiting A2A task canceled after custody.Release(stop) stopped its target
// session (design section 3.3.4 / G2). Already terminal tasks are left unchanged.
func a2aCancelReleased(t *a2aTask) (bool, error) {
	if t.State == a2aCanceled {
		return false, nil
	}
	if relaypriority.A2ATerminal(t.State) {
		return false, errA2ACancel
	}
	for i := range t.Events {
		if t.Events[i].Delivery == a2aQueued {
			t.Events[i].Delivery = a2aDiscarded
		}
	}
	t.append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aCanceled})
	return true, nil
}

// DispatchCollabTurn is reachable only through the manager host. Both kinds
// of recipient use A2A's idle-only delivery and correlated answer observer.
func (s *Service) DispatchCollabTurn(ctx context.Context, req collabwire.TurnDispatchRequest, live func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
	st, err := s.a2aStore()
	if err != nil {
		return collabwire.TurnDispatchOutput{}, err
	}
	allow := func(ctx context.Context, to a2aRef, persona bool) bool {
		cfg := s.a2aConfig(ctx)
		row, err := s.a2aSession(ctx, cfg, to)
		return err == nil && row.Assistant == persona && (row.Manager == "" || row.Manager == s.id) &&
			!s.isAside(ctx, to.Session) && !s.justMeNow(to.Machine, to.Session) && !s.outwardReader(ctx, to.Machine, to.Session) &&
			!s.a2aTargetHiddenByPrivacy(ctx, a2aRef{}, to) && !s.sessionSpacePolicyBlocked(ctx, to.Machine, to.Session) &&
			s.a2aCanSendMessage(ctx, a2aRef{}, to, req.Prompt) == nil
	}
	start := func(owner, request string, to a2aRef) (string, error) {
		// A recovered row may already have crossed the network. Its old
		// approval cannot be attached to a new worker.
		if old, err := st.A2ARequest(ctx, owner, request); err != nil || old != nil {
			return "", errA2ADuplicate
		}
		t, err := s.a2aStart(ctx, st, s.a2aConfig(ctx), a2aCaller{Owner: owner}, to, request, "", req.Prompt, false, nil)
		if err != nil {
			return "", err
		}
		if t.Owner != owner || t.Request != request || t.target() != to || t.source() != (a2aRef{}) {
			return "", errA2ANotFound
		}
		s.a2aSignal()
		return t.ID, nil
	}
	read := func(owner, id string) (a2aTaskView, error) {
		t, err := s.a2aGet(ctx, st, s.a2aConfig(ctx), a2aCaller{Owner: owner}, id)
		if err != nil || t.Owner != owner {
			return a2aTaskView{}, errA2ANotFound
		}
		return t.view(), nil
	}
	discard := func(owner, id string) {
		keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, _ = s.a2aMutate(keep, st, s.a2aConfig(keep), a2aCaller{Owner: owner}, id, a2aCancel)
	}
	return s.a2aWakes.groups.Dispatch(ctx, req, live, s.assistantConversation, allow, start, read, discard)
}
