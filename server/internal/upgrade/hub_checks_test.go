package upgrade_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestMain(main *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "hub" {
		if len(os.Args) != 4 || os.Args[2] != "preflight" || os.Args[3] != upgrade.PreflightDatabaseLedgerArg {
			os.Exit(1)
		}
		if err := upgrade.ServeHubPreflightWithRegistry(context.Background(), os.Stdin, os.Stdout, 10,
			[]byte(`{"format":1}`), upgrade.Registry{}, db.CurrentCompatibility); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(main.Run())
}

func TestCandidatePreflightLegacyWebDevManifest(t *testing.T) {
	manifest, err := update.ParseManifest([]byte(fmt.Sprintf(`{"version":"web-dev-legacy","build":10,
		"files":{"linux-amd64":{}},"min_client_protocol":%d,"hub_preflight":{"format":1}}`, proto.MinClientProtocol)))
	if err != nil {
		t.Fatal(err)
	}
	policy := hubPolicy(t, string(manifest.HubPreflight)).WithClientFloors(manifest.MinAppBuild, manifest.MinClientProtocol)
	snapshot := policy.NewSnapshot(manifest.Build, manifest.Protocol)
	for _, track := range []db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()} {
		snapshot.RequireDatabaseStartup(track, 1, db.MigrationCompatibilitySnapshot{Generation: 1, LatestMigration: 419})
	}
	checks, err := upgrade.RunHubPreflight(t.Context(), os.Args[0], policy, snapshot)
	if err != nil || len(checks) != 0 {
		t.Fatalf("legacy web-dev preflight: %v, %v", checks, err)
	}
}

func publishedCandidateRequest(t *testing.T, protocol int, facts string) string {
	t.Helper()
	declaration, err := upgrade.PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	// An empty installation reports one false predicate per declared rule.
	var rules struct{ Config, Retired []json.RawMessage }
	if err := json.Unmarshal(declaration, &rules); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(make([]bool, len(rules.Config)))
	references, _ := json.Marshal(make([]bool, len(rules.Retired)))
	return fmt.Sprintf(`{"format":1,"policy":%s,"snapshot":{"build":10,"protocol":%d,"config":%s,"references":%s%s}}`,
		declaration, protocol, config, references, facts)
}

func TestCandidatePreflightChecksProjectedMilestones(t *testing.T) {
	const generations = `,"database_generations":{"hub":2,"manager":1}`
	const ledgers = `,"database_ledgers":{
		"hub":{"generation":1,"latest_migration":419,"unified_versions":[419]},
		"manager":{"generation":1,"latest_migration":419,"unified_versions":[419]}}`
	compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy {
		p := db.CurrentCompatibility(track)
		if track == db.HubMigrationTrack() {
			p.Read, p.Write = db.GenerationRange{Min: 2, Max: 2}, db.GenerationRange{Min: 2, Max: 2}
			p.RequiredMigrations = []string{"0428_manager_moved.sql"}
		} else {
			p.RequiredMigrations = []string{"0045_manager_settings.sql"}
		}
		return p
	}
	for _, tc := range []struct {
		name, facts string
		want        []proto.HubUpgradeAffected
	}{
		{"missing on both tracks", ledgers, []proto.HubUpgradeAffected{
			proto.HubUpgradeAffectedHubDatabase, proto.HubUpgradeAffectedManagerDatabase,
		}},
		{"Hub milestone present", strings.Replace(ledgers, `"hub":{"generation":1,`, `"hub":{"generation":1,"migrations":["0428_manager_moved.sql"],`, 1),
			[]proto.HubUpgradeAffected{proto.HubUpgradeAffectedManagerDatabase}},
		{"legacy generation-only caller", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The embedded declaration passed for compilation stays raw; the
			// request policy mirrors what a release manifest injects.
			const rawSource = `{"format":1,"hub_from_generation":1}`
			policy := fmt.Sprintf(`{"format":1,"hub_from_generation":1,"client":{"min_client_protocol":%d}}`, proto.MinClientProtocol)
			request := fmt.Sprintf(`{"format":1,"policy":%s,"snapshot":{"build":10,"protocol":%d%s}}`, policy, proto.Protocol, generations+tc.facts)
			var out bytes.Buffer
			err := upgrade.ServeHubPreflightWithRegistry(t.Context(), strings.NewReader(request), &out, 10, []byte(rawSource), upgrade.HubMigrationRegistry(), compatibility)
			if err != nil {
				t.Fatal(err)
			}
			var reply struct {
				Checks []proto.HubUpgradeCheck `json:"checks"`
			}
			if err := json.Unmarshal(out.Bytes(), &reply); err != nil || len(reply.Checks) != len(tc.want) {
				t.Fatalf("reply %s, want blocking checks for %v: %v", &out, tc.want, err)
			}
			for i, check := range reply.Checks {
				if check.Code != proto.HubUpgradeCodeDatabaseIncompatible || check.Severity != proto.HubUpgradeSeverityBlocking ||
					len(check.Affected) != 1 || check.Affected[0] != tc.want[i] {
					t.Errorf("check %+v, want database incompatibility for %s", check, tc.want[i])
				}
			}
		})
	}
}

func TestCandidatePreflightNegotiatesLegacyLedgerRequest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell candidate fixture")
	}
	policy := hubPolicy(t, `{"format":1}`)
	snapshot := policy.NewSnapshot(10, 1)
	snapshot.RequireDatabaseStartup(db.HubMigrationTrack(), 2,
		db.MigrationCompatibilitySnapshot{Generation: 1, LatestMigration: 419})
	for _, tc := range []struct {
		name, ledgerExit string
		accepted         bool
	}{
		{"old CLI", "2", true},
		{"ledger evaluation failed", "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "candidate")
			script := `#!/bin/sh
if [ "$#" -eq 3 ] && [ "$3" = "--database-ledger" ]; then
	exit ` + tc.ledgerExit + `
fi
read -r request || :
case "$request" in
	*'"database_ledgers"'*) exit 1 ;;
	*'"database_generations":{"hub":2}'*) ;;
	*) exit 1 ;;
esac
printf '%s\n' '{"format":1,"checks":[],"checked_database_writes":true}'
`
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := upgrade.RunHubPreflight(t.Context(), bin, policy, snapshot)
			if (err == nil) != tc.accepted {
				t.Fatalf("candidate accepted=%t, want %t: %v", err == nil, tc.accepted, err)
			}
		})
	}
}

func hubPolicy(t *testing.T, declaration string) upgrade.HubPolicy {
	t.Helper()
	policy, err := upgrade.ParseHubPolicy([]byte(declaration))
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestReferenceHubChecksAreOptIn(t *testing.T) {
	policy := hubPolicy(t, "{}")
	snapshot := policy.NewSnapshot(202612011300, 1)
	snapshot.AddClient(1, 1, 500, true, true)
	if policy.ReadsClients() || policy.ReadsExtensions() || policy.ReadsHubConfig() {
		t.Fatal("empty declaration requested an inventory")
	}
	if checks := policy.Evaluate(snapshot); len(checks) != 0 {
		t.Fatalf("ordinary candidate: %v", checks)
	}
	if n := testing.AllocsPerRun(100, func() { _ = policy.Evaluate(snapshot) }); n != 0 {
		t.Fatalf("empty declaration used %g allocations", n)
	}
}

func TestPublishedPolicyAndCandidateAgree(t *testing.T) {
	declaration, err := upgrade.PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	policy := hubPolicy(t, string(declaration))
	enabled := proto.MinClientProtocol > 0 || proto.MinAppBuild > 0
	if !policy.Declared() || policy.ReadsClients() != enabled {
		t.Fatalf("unexpected preflight or client inventory requirement: %s", declaration)
	}
	for _, protocol := range []int{0, proto.Protocol} {
		clients := fmt.Sprintf(`,"clients":[{"initiating":true},{"active":true,"build":%d,"protocol":%d,"min_hub_protocol":%d}]`,
			proto.MinAppBuild, proto.MinClientProtocol, proto.Protocol)
		payload := publishedCandidateRequest(t, protocol, clients)
		var output bytes.Buffer
		if err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(payload), &output, 10); err != nil ||
			strings.Contains(output.String(), "initiating_client") != enabled || strings.Contains(output.String(), "active_clients") {
			t.Fatalf("published declaration with protocol %d: %s, %v", protocol, &output, err)
		}
	}
}

func TestCandidateRejectsInconsistentDeclarations(t *testing.T) {
	declaration, err := upgrade.PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, policy string
		protocol     int
	}{
		{"missing declaration", `{}`, proto.Protocol},
		{"null declaration", `null`, proto.Protocol},
		{"unknown format", `{"format":2}`, proto.Protocol},
		{"missing declaration with legacy protocol", `{}`, 0},
		{"different protocol", string(declaration), proto.Protocol + 1},
		{"different build floor", fmt.Sprintf(`{"format":1,"client":{"min_app_build":%d}}`, proto.MinAppBuild+1), proto.Protocol},
		{"different protocol floor", fmt.Sprintf(`{"format":1,"client":{"min_client_protocol":%d}}`, proto.MinClientProtocol+1), proto.Protocol},
		{"different reverse check", `{"format":1,"client":{"check_client_hub_floor":true}}`, proto.Protocol},
		{"different extension check", fmt.Sprintf(`{"format":1,"extensions":%t}`, !hubPolicy(t, string(declaration)).ReadsExtensions()), proto.Protocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := fmt.Sprintf(`{"format":1,"policy":%s,"snapshot":{"build":10,"protocol":%d}}`, test.policy, test.protocol)
			var output bytes.Buffer
			err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(payload), &output, 10)
			if err == nil || output.Len() != 0 {
				t.Fatalf("expected refusal without a verdict, got %s, %v", &output, err)
			}
		})
	}
}

func TestReferenceInstalledExtensionConflicts(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"extensions":true,"extension_capabilities":{"feature-consumer":["future_capability"]}}`)
	snapshot := policy.NewSnapshot(202612011300, 1)
	engine := json.RawMessage(`{"engines":{"persona":"<202612010000"}}`)
	for _, ext := range []struct {
		id      string
		enabled bool
		engine  json.RawMessage
	}{
		{"active", true, engine},
		{"retained", false, engine},
		{"feature-consumer", true, nil},
		{"compatible", true, json.RawMessage(`{"engines":{"persona":">=202611010000"}}`)},
	} {
		if err := policy.ReadExtension(&snapshot, ext.id, ext.enabled, ext.engine, nil); err != nil {
			t.Fatal(err)
		}
	}
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeExtensionIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedExtensions},
		expectedCheck{proto.HubUpgradeCodeExtensionIncompatible, proto.HubUpgradeSeverityWarning, proto.HubUpgradeAffectedExtensions},
		expectedCheck{proto.HubUpgradeCodeExtensionIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedExtensions})
}

func TestReferenceClientFloorsInBothDirections(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"client":{"min_app_build":10,"min_client_protocol":2}}`)
	snapshot := policy.NewSnapshot(202612011300, 1)
	snapshot.AddClient(10, 2, 2, true, true)   // the app needs a newer Hub
	snapshot.AddClient(9, 2, 1, true, false)   // the Hub needs a newer app build
	snapshot.AddClient(50, 1, 1, false, false) // an offline app speaks an older protocol
	snapshot.AddClient(10, 2, 1, true, false)  // matching floors pass
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeClientIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedInitiatingClient},
		expectedCheck{proto.HubUpgradeCodeClientIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedActiveClients},
		expectedCheck{proto.HubUpgradeCodeClientIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedOfflineClients})
}

func TestHubUpgradeDecision(t *testing.T) {
	client := proto.HubUpgradeCheck{Category: proto.HubUpgradeCategoryClient, Code: proto.HubUpgradeCodeClientIncompatible, Severity: proto.HubUpgradeSeverityBlocking}
	legacyOffline := client
	legacyOffline.Severity = proto.HubUpgradeSeverityWarning
	advisory := proto.HubUpgradeCheck{Category: proto.HubUpgradeCategoryExtension, Code: proto.HubUpgradeCodeExtensionIncompatible, Severity: proto.HubUpgradeSeverityWarning}
	for _, checks := range [][]proto.HubUpgradeCheck{nil, {advisory}} {
		if risk := upgrade.DecideHubUpgrade(checks, nil); risk != "" {
			t.Fatalf("ordinary checks %v produced %q", checks, risk)
		}
	}
	for _, check := range []proto.HubUpgradeCheck{client, legacyOffline} {
		if risk := upgrade.DecideHubUpgrade([]proto.HubUpgradeCheck{advisory, check}, nil); risk != proto.HubUpgradeRiskClientCompatWarning {
			t.Fatalf("client finding %v produced %q", check, risk)
		}
	}
	for _, blocker := range []proto.HubUpgradeCheck{
		{Category: proto.HubUpgradeCategoryDb, Code: proto.HubUpgradeCodeDatabaseIncompatible},
		{Category: proto.HubUpgradeCategoryConfig, Code: proto.HubUpgradeCodeCheckRequired},
		{Category: proto.HubUpgradeCategoryDb, Code: proto.HubUpgradeCodeTopologyUnsupported},
		{Category: proto.HubUpgradeCategoryDb, Code: proto.HubUpgradeCodeBackupUnavailable},
		{Category: proto.HubUpgradeCategoryClient, Code: proto.HubUpgradeCodeCheckRequired},
		{Category: proto.HubUpgradeCategoryConfig, Code: proto.HubUpgradeCodeClientIncompatible},
	} {
		blocker.Severity = proto.HubUpgradeSeverityBlocking
		for _, checks := range [][]proto.HubUpgradeCheck{{blocker}, {client, blocker}, {blocker, legacyOffline}} {
			if risk := upgrade.DecideHubUpgrade(checks, nil); risk != proto.HubUpgradeRiskHardBlock {
				t.Fatalf("downgraded %v to %q", checks, risk)
			}
		}
	}
	recovery := &proto.HubUpgradeAttempt{Phase: proto.HubUpgradePhaseRecoveryBlocked}
	if risk := upgrade.DecideHubUpgrade([]proto.HubUpgradeCheck{client}, recovery); risk != proto.HubUpgradeRiskHardBlock {
		t.Fatalf("recovery produced %q", risk)
	}
}

func TestCheckClientCompatibility(t *testing.T) {
	compatible, old, hub := upgrade.ClientCompatible(), upgrade.ClientTooOld(), upgrade.HubTooOld()
	for _, test := range []struct {
		name                    string
		minProtocol, minBuild   int
		protocol, minHub, build int
		web                     bool
		want                    upgrade.ClientCompatibility
	}{
		{"legacy", 0, 0, 0, 0, 0, false, compatible},
		{"legacy partial", 0, 0, 2, 0, 0, false, compatible},
		{"legacy needs newer Hub", 0, 0, 0, 2, 0, false, hub},
		{"first protocol", 1, 0, 1, 1, 0, false, compatible},
		{"missing Hub requirement", 2, 0, 2, 0, 0, false, old},
		{"invalid Hub requirement", 2, 0, 2, -1, 0, false, old},
		{"missing protocol", 0, 10, 0, 1, 10, false, old},
		{"invalid protocol", 0, 10, -1, 2, 10, false, old},
		{"old protocol", 2, 10, 1, 1, 10, false, old},
		{"matching floors", 2, 10, 2, 1, 10, false, compatible},
		{"newer client", 2, 10, 3, 1, 11, false, compatible},
		{"missing build", 2, 10, 2, 1, 0, false, old},
		{"old build", 0, 10, 2, 1, 9, false, old},
		{"old Hub", 2, 10, 2, 2, 10, false, hub},
		{"build precedes Hub", 2, 10, 2, 2, 9, false, old},
		{"CLI", 2, 0, 2, 1, 0, false, compatible},
		{"future floor", 3, 0, 2, 2, 0, false, old},
		{"web without build", 0, 10, 2, 1, 0, true, compatible},
		{"web partial", 0, 10, 2, 0, 0, true, old},
		{"web missing protocol", 0, 10, 0, 1, 0, true, old},
		{"web old protocol", 2, 10, 1, 1, 0, true, old},
		{"web old Hub", 2, 10, 2, 2, 0, true, hub},
	} {
		policy := upgrade.HubPolicy{}.WithClientFloors(test.minBuild, test.minProtocol)
		if got := policy.CheckClient(1, test.build, test.protocol, test.minHub, !test.web); got != test.want {
			t.Errorf("%s: got %v, want %v", test.name, got, test.want)
		}
	}
}

func TestReferenceRetiredAPIAndMCPReferences(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"retired":[
		{"kind":"api","name":"/api/v1/sample","config_path":"integration.endpoint"},
		{"kind":"mcp","name":"sample_tool","config_path":"tools","extension":"sample","warning":true},
		{"kind":"mcp","name":"sample_tool","config_path":"tools","extension":"disabled"}]}`)
	snapshot := policy.NewSnapshot(1, 1)
	policy.ReadHubConfig(&snapshot, json.RawMessage(`{"integration":{"endpoint":"/api/v1/sample"}}`))
	for _, id := range []string{"sample", "disabled"} {
		if err := policy.ReadExtension(&snapshot, id, id == "sample", nil, json.RawMessage(`{"tools":["current_tool","sample_tool"]}`)); err != nil {
			t.Fatal(err)
		}
	}
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeAPIMcpChange, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedHubAPI},
		expectedCheck{proto.HubUpgradeCodeAPIMcpChange, proto.HubUpgradeSeverityWarning, proto.HubUpgradeAffectedMcpTools})
}

func TestReferenceConfigCompatibility(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"config":[{"path":"sample.version","min_version":2},
		{"path":"sample.legacy","warning":true},{"path":"sample.missing"},{"path":"compatible","min_version":2}]}`)
	snapshot := policy.NewSnapshot(1, 1)
	policy.ReadHubConfig(&snapshot, json.RawMessage(`{"sample":{"version":1,"legacy":true},"compatible":2}`))
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeConfigurationIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedConfiguration},
		expectedCheck{proto.HubUpgradeCodeConfigurationIncompatible, proto.HubUpgradeSeverityWarning, proto.HubUpgradeAffectedConfiguration})
}

type expectedCheck struct {
	code     proto.HubUpgradeCode
	severity proto.HubUpgradeSeverity
	affected proto.HubUpgradeAffected
}

func assertHubChecks(t *testing.T, policy upgrade.HubPolicy, snapshot upgrade.HubSnapshot, want ...expectedCheck) {
	t.Helper()
	checks := policy.Evaluate(snapshot)
	if len(checks) != len(want) {
		t.Fatalf("findings = %+v", checks)
	}
	for i, check := range checks {
		if check.Code != want[i].code || check.Severity != want[i].severity || len(check.Affected) != 1 ||
			check.Affected[0] != want[i].affected || !check.NextStep.Valid() || !check.Category.Valid() {
			t.Errorf("finding %d = %+v, want %+v", i, check, want[i])
		}
	}
}

func TestCandidatePreflightProtocolIsReadOnlyAndBounded(t *testing.T) {
	payload := publishedCandidateRequest(t, proto.Protocol, "")
	var output bytes.Buffer
	if err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(payload), &output, 10); err != nil ||
		!strings.Contains(output.String(), `"checks":[]`) {
		t.Fatalf("serve: %v %s", err, &output)
	}
	for _, invalid := range []string{payload + "{}", strings.Repeat(" ", 65<<10), strings.Replace(payload, "\"build\":10", "\"build\":11", 1)} {
		if err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(invalid), &output, 10); err == nil {
			t.Fatal("accepted invalid preflight snapshot")
		}
	}
	if runtime.GOOS == "windows" {
		t.Skip("exec fixture uses a Unix shell")
	}
	t.Setenv("PERSONA_PREFLIGHT_PRIVATE", "fixture-only")
	for _, tc := range []struct {
		name, script string
		ok, timeout  bool
	}{
		{"valid", `[ -z "$PERSONA_PREFLIGHT_PRIVATE" ] || exit 1
printf '%s' '{"format":1,"checks":[]}'`, true, false},
		{"bad output", `printf '%s' 'fixture-private-output'`, false, false},
		{"unknown format", `printf '%s' '{"format":19,"checks":[]}'`, false, false},
		{"too much output", `/usr/bin/head -c 100000 /dev/zero`, false, false},
		{"timeout", `exec /bin/sleep 20`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "candidate")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			policy := hubPolicy(t, `{"format":1,"extensions":true}`)
			ctx := t.Context()
			if tc.timeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}
			_, err := upgrade.RunHubPreflight(ctx, bin, policy, policy.NewSnapshot(1, 1))
			if (err == nil) != tc.ok || errors.Is(err, context.DeadlineExceeded) != tc.timeout ||
				err != nil && strings.Contains(err.Error(), "fixture-private-output") {
				t.Fatalf("candidate verdict: %v", err)
			}
		})
	}
}

func TestCandidatePreflightChecksActiveDatabaseWrites(t *testing.T) {
	payload := publishedCandidateRequest(t, proto.Protocol, `,"database_generations":{"hub":2,"manager":2}`)
	var out bytes.Buffer
	if err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(payload), &out, 10); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Checked bool                    `json:"checked_database_writes"`
		Checks  []proto.HubUpgradeCheck `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Checked || len(response.Checks) != 1 ||
		response.Checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible ||
		response.Checks[0].Severity != proto.HubUpgradeSeverityBlocking ||
		len(response.Checks[0].Affected) != 1 || response.Checks[0].Affected[0] != proto.HubUpgradeAffectedManagerDatabase {
		t.Fatalf("wrong generation verdict: %s", &out)
	}
	if runtime.GOOS == "windows" {
		return
	}
	policy := hubPolicy(t, `{"format":1}`)
	snapshot := policy.NewSnapshot(10, 1)
	snapshot.RequireDatabaseStartup(db.HubMigrationTrack(), 1, db.MigrationCompatibilitySnapshot{Generation: 1})
	snapshot.RequireDatabaseStartup(db.ManagerMigrationTrack(), 2, db.MigrationCompatibilitySnapshot{Generation: 2})
	for _, tc := range []struct {
		name, reply string
		accepted    bool
	}{
		{"old protocol reply", `{"format":1,"checks":[]}`, false},
		{"write compatibility verified", `{"format":1,"checks":[],"checked_database_writes":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "candidate")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s' '"+tc.reply+"'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := upgrade.RunHubPreflight(t.Context(), bin, policy, snapshot); (err == nil) != tc.accepted {
				t.Fatalf("candidate accepted=%t, error=%v", err == nil, err)
			}
		})
	}
}

func TestCandidatePreflightBlocksContractMigrationDDL(t *testing.T) {
	payload := publishedCandidateRequest(t, proto.Protocol, `,"database_generations":{"hub":1,"manager":1}`)
	contractCheck := func(track db.MigrationTrack) ([]db.MigrationContractViolation, error) {
		if track == db.ManagerMigrationTrack() {
			return []db.MigrationContractViolation{{
				Part:      "manager",
				Migration: "20261204120000_drop_col.sql",
				Rule:      "drop_column",
				Detail:    "ALTER TABLE todos DROP COLUMN legacy breaks N-1 queries",
			}}, nil
		}
		return nil, nil
	}
	var out bytes.Buffer
	if err := upgrade.ServeHubPreflightWithChecks(
		t.Context(), strings.NewReader(payload), &out, 10, upgrade.HubMigrationRegistry(), db.CurrentCompatibility, contractCheck,
	); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Checked bool                    `json:"checked_database_writes"`
		Checks  []proto.HubUpgradeCheck `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Checked || len(response.Checks) != 1 ||
		response.Checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible ||
		response.Checks[0].Severity != proto.HubUpgradeSeverityBlocking ||
		len(response.Checks[0].Affected) != 1 || response.Checks[0].Affected[0] != proto.HubUpgradeAffectedManagerDatabase {
		t.Fatalf("contract DDL violation not blocked: %s", &out)
	}
}
