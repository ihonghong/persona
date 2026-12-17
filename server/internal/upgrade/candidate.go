package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

type candidateRequest struct {
	Format       int             `json:"format"`
	Policy       hubPolicyWire   `json:"policy"`
	Snapshot     hubSnapshotWire `json:"snapshot"`
	RequireChain bool            `json:"require_chain,omitempty"`
}

type candidateResponse struct {
	Format                int                     `json:"format"`
	Checks                []proto.HubUpgradeCheck `json:"checks"`
	CheckedDatabaseWrites bool                    `json:"checked_database_writes,omitempty"`
	CheckedChain          bool                    `json:"checked_chain,omitempty"`
	BridgeVersion         string                  `json:"bridge_version,omitempty"`
}

// Pin the verified stable bridge that carries client protocol 2 across all
// five clients. The next stable release may require it for older clients.
const recommendedBridgeVersion = "v0.20.0"

var stableBridge = lazyre.New(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

type bridgeRequired struct{ version string }

func (bridgeRequired) Error() string { return "candidate did not prove the required migration chain" }

// BridgeRecommendation distinguishes an unsupported upgrade path from a
// transient check failure. An empty recommendation calls for generic advice.
func BridgeRecommendation(err error) *string {
	var bridge bridgeRequired
	if !errors.As(err, &bridge) {
		return nil
	}
	return PublicBridgeVersion(bridge.version)
}

func validBridgeVersion(version string) bool {
	return len(version) <= 32 && stableBridge.MatchString(version)
}

// Only the Hub executables have a version command. Read it lazily for a
// named recommendation, without extending the legacy preflight wire format.
func requireBridge(ctx context.Context, version string) error {
	if !validBridgeVersion(version) {
		return bridgeRequired{}
	}
	info, ok := debug.ReadBuildInfo()
	if ok && (strings.HasSuffix(info.Path, "/cmd/personad") || strings.HasSuffix(info.Path, "/cmd/persona-hub")) {
		self, err := os.Executable()
		if err != nil {
			return bridgeRequired{}
		}
		build, err := update.BuildOf(ctx, self)
		current, _, _ := strings.Cut(build, "\n")
		if err != nil {
			return bridgeRequired{}
		}
		return bridgeAfter(current, version)
	}
	return bridgeRequired{version}
}

func bridgeAfter(current, version string) error {
	if !update.NewerVersion(version, current) {
		return bridgeRequired{}
	}
	return bridgeRequired{version}
}

// PublicBridgeVersion keeps a bridge recommendation present even when its
// version must be omitted from the message.
func PublicBridgeVersion(version string) *string {
	if !validBridgeVersion(version) {
		version = ""
	}
	return &version
}

// BridgeMessage keeps candidate diagnostics out of localized status and history.
func BridgeMessage(version string) error {
	if !validBridgeVersion(version) {
		return i18n.Err("hub-selfupdate.upgrade_bridge")
	}
	return i18n.Err("hub-selfupdate.upgrade_bridge_version", i18n.Args{"version": version})
}

// A release declares the last predecessor. The ledger reports the live
// generation, while database_generations describes the projected startup.
func (r candidateRequest) needsChain() bool {
	l := r.Snapshot.DatabaseLedgers
	return l != nil && (l.Hub.needsChain(r.Policy.HubFrom) || l.Manager.needsChain(r.Policy.ManagerFrom))
}

func (l *candidateLedger) needsChain(from int64) bool {
	return l != nil && !l.Fresh && l.Generation >= db.BaselineGeneration && from > l.Generation
}

// PreflightDatabaseLedgerArg opts in to the ledger snapshot. Older candidate CLIs reject the flag with exit 2.
const PreflightDatabaseLedgerArg = "--database-ledger"

// RunHubPreflight invokes a publisher-verified candidate with only the selected facts on stdin. Bound time and
// output even if that program hangs or violates the protocol. Candidate diagnostics never enter update status.
func RunHubPreflight(ctx context.Context, binary string, policy HubPolicy, snapshot HubSnapshot) ([]proto.HubUpgradeCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request := candidateRequest{Format: preflightFormat, Policy: policy.rules, Snapshot: snapshot.data}
	request.RequireChain = request.needsChain()
	var args []string
	if snapshot.data.DatabaseLedgers != nil {
		args = []string{PreflightDatabaseLedgerArg}
	}
	out, err := runCandidatePreflight(ctx, binary, request, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 2 && len(args) != 0 {
		if request.RequireChain {
			return nil, requireBridge(ctx, recommendedBridgeVersion)
		}
		// The legacy command accepts only generations and rejects unknown JSON fields.
		request.Snapshot.DatabaseLedgers = nil
		out, err = runCandidatePreflight(ctx, binary, request)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	var response candidateResponse
	if err := decodePreflight(out, &response); err != nil || response.Format != preflightFormat || response.Checks == nil {
		return nil, errors.New("candidate Hub preflight returned an invalid response")
	}
	if snapshot.data.DatabaseGenerations != nil && !response.CheckedDatabaseWrites {
		return nil, errors.New("candidate Hub preflight did not check database writes")
	}
	if !request.RequireChain && response.CheckedChain {
		return nil, errors.New("candidate Hub preflight returned an unsolicited chain response")
	}
	databaseBlocked := false
	for _, check := range response.Checks {
		if !check.Category.Valid() || !check.Severity.Valid() || !check.Code.Valid() || !check.NextStep.Valid() {
			return nil, errors.New("candidate Hub preflight returned an unknown finding")
		}
		for _, kind := range check.Affected {
			if !kind.Valid() {
				return nil, errors.New("candidate Hub preflight returned an unknown affected object")
			}
		}
		if check.Category == proto.HubUpgradeCategoryDb && check.Code == proto.HubUpgradeCodeDatabaseIncompatible &&
			check.Severity == proto.HubUpgradeSeverityBlocking {
			databaseBlocked = true
		}
	}
	// A previous candidate could send a bridge hint alongside a failed
	// chain. Preserve its verified findings, including the affected track.
	if databaseBlocked {
		return response.Checks, nil
	}
	if request.RequireChain && !response.CheckedChain {
		return nil, requireBridge(ctx, response.BridgeVersion)
	}
	if response.BridgeVersion != "" {
		return nil, errors.New("candidate Hub preflight returned an unsolicited bridge recommendation")
	}
	return response.Checks, nil
}

func runCandidatePreflight(ctx context.Context, binary string, request candidateRequest, args ...string) ([]byte, error) {
	payload, err := json.Marshal(request)
	if err != nil || len(payload) > preflightLimit {
		return nil, errors.New("Hub preflight snapshot exceeds the protocol budget")
	}
	cmd := exec.CommandContext(ctx, binary, append([]string{"hub", "preflight"}, args...)...)
	cmd.Env = []string{}
	cmd.Dir = filepath.Dir(binary)
	cmd.Stdin = bytes.NewReader(payload)
	var out candidateOutput
	cmd.Stdout, cmd.WaitDelay = &out, 200*time.Millisecond
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && len(args) != 0 && exit.ExitCode() == 2 {
			return nil, exit // Only a generation-only retry can handle this legacy CLI.
		}
		return nil, errors.New("candidate Hub preflight did not complete")
	}
	return out.buffer.Bytes(), nil
}

type candidateOutput struct{ buffer bytes.Buffer }

func (b *candidateOutput) Write(p []byte) (int, error) {
	if len(p) > preflightLimit-b.buffer.Len() {
		return 0, errors.New("candidate Hub preflight output is too large")
	}
	return b.buffer.Write(p)
}

// ServeHubPreflight is the candidate's read-only command. It opens neither configuration nor PostgreSQL.
func ServeHubPreflight(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64) error {
	return ServeHubPreflightWithChecks(ctx, in, out, binaryBuild, HubMigrationRegistry(), db.CurrentCompatibility, db.CheckTrackMigrations)
}

// ServeHubPreflightWithRegistry pairs an alternate migration registry with its non-client declaration.
func ServeHubPreflightWithRegistry(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64, source []byte, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy) error {
	return serveHubPreflight(in, out, binaryBuild, source, registry, compatibility, db.CheckTrackMigrations)
}

// ServeHubPreflightWithChecks runs the read-only contract including expand-only SQL migration verification.
func ServeHubPreflightWithChecks(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy,
	contractCheck func(db.MigrationTrack) ([]db.MigrationContractViolation, error)) error {
	return serveHubPreflight(in, out, binaryBuild, publishedHubPolicy, registry, compatibility, contractCheck)
}

func serveHubPreflight(in io.Reader, out io.Writer, binaryBuild int64, source []byte, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy,
	contractCheck func(db.MigrationTrack) ([]db.MigrationContractViolation, error)) error {
	if contractCheck == nil {
		contractCheck = db.CheckTrackMigrations
	}
	payload, err := io.ReadAll(io.LimitReader(in, preflightLimit+1))
	if err != nil {
		return err
	}
	var request candidateRequest
	if err := decodePreflight(payload, &request); err != nil || request.Format != preflightFormat || request.Snapshot.Build != binaryBuild {
		return errors.New("invalid candidate Hub preflight request")
	}
	if request.Snapshot.Protocol == 0 {
		request.Snapshot.Protocol = proto.Protocol
	}
	if request.Snapshot.Protocol != proto.Protocol {
		return errors.New("candidate Hub protocol does not match this build")
	}
	if err := request.Policy.verifyCompiled(source, registry); err != nil {
		return err
	}
	policy := HubPolicy{request.Policy}
	if len(request.Snapshot.References) != len(policy.rules.Retired) || len(request.Snapshot.Config) != len(policy.rules.Config) {
		return errors.New("candidate Hub preflight snapshot does not match its declaration")
	}
	if request.RequireChain != request.needsChain() {
		return errors.New("candidate Hub preflight chain requirement does not match the ledger")
	}
	checks := policy.Evaluate(HubSnapshot{request.Snapshot})
	generations := request.Snapshot.DatabaseGenerations
	ledgers := request.Snapshot.DatabaseLedgers
	if ledgers != nil && (generations == nil || (ledgers.Hub != nil || request.RequireChain) && generations.Hub == 0 ||
		ledgers.Manager != nil && generations.Manager == 0) {
		return errors.New("missing database generation for candidate Hub preflight")
	}
	writes := generations.checkWrites(func(track db.MigrationTrack, generation int64) bool {
		p := compatibility(track)
		if p.Track != track {
			return false
		}
		if ledgers == nil {
			// A generation-only caller cannot attest to milestones. Keep its original check.
			return p.SupportsWritesAt(generation)
		}
		ledger := ledgers.forTrack(track)
		if ledger == nil {
			return false
		}
		return registry.checkCandidateStartup(p, policy.predecessor(track), generation, ledger) == nil
	})
	checks = append(checks, writes...)
	for _, spec := range []struct {
		track    db.MigrationTrack
		affected proto.HubUpgradeAffected
	}{
		{db.HubMigrationTrack(), proto.HubUpgradeAffectedHubDatabase},
		{db.ManagerMigrationTrack(), proto.HubUpgradeAffectedManagerDatabase},
	} {
		violations, err := contractCheck(spec.track)
		if err != nil {
			return err
		}
		if len(violations) != 0 {
			checks = appendDatabaseBlock(checks, spec.affected)
		}
	}
	if checks == nil {
		checks = []proto.HubUpgradeCheck{}
	}
	response := candidateResponse{Format: preflightFormat, Checks: checks, CheckedDatabaseWrites: generations != nil}
	response.CheckedChain = request.RequireChain && len(writes) == 0
	return json.NewEncoder(out).Encode(response)
}
