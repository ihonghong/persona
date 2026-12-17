package backup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Bounded rotating outbound composer telemetry logs at the knowledge-base root
// (outbound_compose.jsonl and outbound_compose.jsonl.1) must never enter a whole-install backup
// bundle across any kb_dir layout, while nested user files with the same basename remain preserved.
func TestCreateExcludesOutboundComposeTelemetryAcrossKnowledgeBaseLayouts(t *testing.T) {
	for _, layout := range []struct {
		name            string
		configureKB     func(t *testing.T, fixture *backupFixture) string
		allowExternalKB bool
	}{
		{
			name: "default",
			configureKB: func(_ *testing.T, fixture *backupFixture) string {
				return filepath.Join(fixture.home, "data")
			},
		},
		{
			name: "nested",
			configureKB: func(t *testing.T, fixture *backupFixture) string {
				config := `{"database_name":"persona_manager","kb_dir":"kb"}`
				writeFixtureFile(t, filepath.Join(fixture.home, "managers", "assistant", "manager.json"), []byte(config))
				return filepath.Join(fixture.home, "managers", "assistant", "kb")
			},
		},
		{
			name: "external",
			configureKB: func(t *testing.T, fixture *backupFixture) string {
				external := filepath.Join(t.TempDir(), "external-kb")
				raw, err := json.Marshal(map[string]string{"database_name": "persona_manager", "kb_dir": external})
				if err != nil {
					fatal(t, err)
				}
				writeFixtureFile(t, filepath.Join(fixture.home, "managers", "assistant", "manager.json"), raw)
				return external
			},
			allowExternalKB: true,
		},
	} {
		t.Run(layout.name, func(t *testing.T) {
			fixture := newBackupFixture(t, "persona_manager")
			kb := layout.configureKB(t, fixture)

			for _, rel := range []string{"outbound_compose.jsonl", "outbound_compose.jsonl.1", "outbound_doc_writes.jsonl", "outbound_doc_writes.jsonl.1"} {
				writeFixtureFile(t, filepath.Join(kb, rel), []byte(`{"mode":"shadow","outcome":"composed"}`+"\n"))
			}
			kept := map[string][]byte{
				filepath.Join("notes", "outbound_compose.jsonl"):    []byte("user note kept\n"),
				filepath.Join("notes", "outbound_doc_writes.jsonl"): []byte("user doc note kept\n"),
				filepath.Join("projects", "demo", "summary.md"):     []byte("# Demo\n"),
			}
			for rel, body := range kept {
				writeFixtureFile(t, filepath.Join(kb, rel), body)
			}

			operator := fixture.operator()
			if _, err := operator.Create(context.Background(), fixture.options()); err != nil {
				fatal(t, err)
			}
			manifest, _, err := readBundleManifest(fixture.output)
			if err != nil {
				fatal(t, err)
			}
			for _, name := range listArchiveMembers(t, fixture.output) {
				if name == "kb/outbound_compose.jsonl" || strings.HasPrefix(name, "kb/outbound_compose.jsonl.") ||
					name == "kb/outbound_doc_writes.jsonl" || strings.HasPrefix(name, "kb/outbound_doc_writes.jsonl.") {
					errorf(t, "bundle archive contains excluded outbound transient file %s", name)
				}
			}
			for _, entry := range manifest.Files {
				if entry.Path == "kb/outbound_compose.jsonl" || strings.HasPrefix(entry.Path, "kb/outbound_compose.jsonl.") ||
					entry.Path == "kb/outbound_doc_writes.jsonl" || strings.HasPrefix(entry.Path, "kb/outbound_doc_writes.jsonl.") {
					errorf(t, "manifest lists excluded outbound transient file %s", entry.Path)
				}
			}
			for rel := range kept {
				member := "kb/" + filepath.ToSlash(rel)
				if !hasMember(manifest, member) {
					errorf(t, "manifest omitted kept knowledge-base member %s", member)
				}
			}

			fixture.mutate(t)
			if _, err := operator.Restore(context.Background(), Options{
				Home:            fixture.home,
				Bundle:          fixture.output,
				WritesQuiesced:  true,
				AllowExternalKB: layout.allowExternalKB,
			}); err != nil {
				fatal(t, err)
			}
			for rel, body := range kept {
				assertFile(t, filepath.Join(kb, rel), body)
			}
			for _, rel := range []string{"outbound_compose.jsonl", "outbound_compose.jsonl.1", "outbound_doc_writes.jsonl", "outbound_doc_writes.jsonl.1"} {
				if _, err := os.Lstat(filepath.Join(kb, rel)); !os.IsNotExist(err) {
					errorf(t, "restored knowledge base unexpectedly contains %s (err=%v)", rel, err)
				}
			}
		})
	}
}
