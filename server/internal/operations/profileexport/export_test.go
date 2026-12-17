package profileexport

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func readTree(t *testing.T, dir string, private bool) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !private {
			files[name+"/metadata"] = fmt.Sprint(info.Mode(), info.ModTime().UnixNano())
		}
		if entry.IsDir() {
			if private && info.Mode().Perm() != 0700 {
				t.Errorf("directory mode %s: %v", name, info.Mode())
			}
			return nil
		}
		if !info.Mode().IsRegular() || private && info.Mode().Perm() != 0600 {
			t.Errorf("file mode %s: %v", name, info.Mode())
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		files[name] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func readArchive(t *testing.T, file string) map[string]string {
	t.Helper()
	input, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("archive is not private", err)
	}
	compressed, err := gzip.NewReader(input)
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	files := map[string]string{}
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if !validPath(strings.TrimSuffix(header.Name, "/")) {
			t.Fatal("bad tar path")
		}
		if header.Typeflag == tar.TypeDir && header.Mode == 0700 {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Mode != 0600 {
			t.Fatal("bad tar member type or mode")
		}
		if _, ok := files[header.Name]; ok {
			t.Fatal("duplicate tar entry")
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = string(data)
	}
	if _, err := io.Copy(io.Discard, compressed); err != nil {
		t.Fatal(err)
	}
	return files
}

func checkBundle(t *testing.T, files map[string]string, result manifest) {
	t.Helper()
	var saved manifest
	if err := json.Unmarshal([]byte(files["manifest.json"]), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.FormatVersion != 1 || saved.ManagerID != result.ManagerID || !saved.ExportedAt.Equal(result.ExportedAt) || !slices.Equal(saved.Files, result.Files) || len(files) != saved.Summary.Files+1 {
		t.Fatal("manifest disagrees with result or file count")
	}
	var size int64
	for _, entry := range saved.Files {
		text, ok := files[entry.Path]
		if !ok || entry.Bytes != int64(len(text)) || entry.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(text))) {
			t.Errorf("bad inventory for %s", entry.Path)
		}
		size += entry.Bytes
	}
	if size != saved.Summary.Bytes {
		t.Error("byte count differs")
	}
	for name, data := range files {
		for _, marker := range []string{"omitted-", "secret.key", "handles.key", "model-settings.key", "session_id", "conversation_histories", "conversation_items", "node_model.", "card_ledger", "key_sealed", "api_key", "password_enc"} {
			if strings.Contains(name+data, marker) {
				t.Errorf("%s leaked %q", name, marker)
			}
		}
	}
}

func TestBundleAndPreview(t *testing.T) {
	url := databaseFixture(t, seedProfile+`
INSERT INTO conversation_histories(machine_id,session_id,history) VALUES ('old','old','omitted-history');
INSERT INTO conversation_items(machine_id,session_id,item_id,seq,position,payload,complete,source_bytes) VALUES ('old','old','old',1,0,'omitted-transcript',true,18);`)
	parent := t.TempDir()
	home := filepath.Join(parent, "home")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(parent, "claude"))
	t.Setenv("PERSONA_DATABASE_URL", "")
	put(t, home, "hub.json", `{"token":"omitted-hub"}`)
	put(t, home, "managers/assistant/manager.json", `{"assistant":{"notes":"omitted-replaced"},"ai":{"api_key_file":"omitted-path","model":"default-model"}}`)
	src, err := discover(home, options{managerID: "assistant", databaseURL: url})
	if err != nil {
		t.Fatal(err)
	}
	put(t, src.memory, "MEMORY.md", "Keep it short")
	put(t, src.memory, ".backup/log.md", "omitted-memory-backup")
	put(t, home, "data/projects/plant/meta.json", `{"name":"Summer garden","secret":"omitted-meta"}`)
	put(t, home, "data/projects/plant/summary.md", "# Garden\n")
	put(t, home, "data/projects/plant/log.md", "Timeline")
	put(t, home, "data/topics/herbs/summary.md", "Herbs")
	put(t, home, "data/chats/group/messages/day.md", "Chat archive")
	put(t, home, "data/recordings/one/minutes.md", "Minutes")
	put(t, home, "data/people/one/summary.md", "password: omitted-inline")
	put(t, home, "extensions/data/old/list.json", `{"items":[{"title":"Watering","api_key":"omitted-key"},{"name":"client_secret","value":"omitted-pair"}],"secret":"omitted-ext"}`)
	const safeJSON = `{"schedule":  ["water", "repot"],"serial":9007199254740993}`
	put(t, home, "extensions/data/old/safe.json", safeJSON)
	put(t, home, "extensions/data/old/nested/entry.txt", "water plants")
	put(t, home, "extensions/data/old/nested/auth.txt", "Authorization: Bearer omitted-bearer")
	put(t, home, "extensions/data/old/identity.pem", "-----BEGIN PRIVATE KEY-----\nomitted-private")
	put(t, home, "extensions/data/old/opaque.db", "\x00omitted-binary")
	for _, name := range strings.Fields(`secret.key handles.key tls/private.pem managers/assistant/secret.key managers/assistant/model-settings.key
		data/.search/snapshot.md data/.owner-identities.enc data/.lock data/projects/plant/.lock data/recordings/one/attachments/audio/private.md data/outbound_compose.jsonl data/outbound_compose.jsonl.1 data/outbound_doc_writes.jsonl data/outbound_doc_writes.jsonl.1
		extensions/data/uninstalled/data.txt extensions/data/old/cache/bad.txt extensions/data/old/backups/bad.txt extensions/data/old/run/bad.txt
		extensions/data/old/staging/bad.txt extensions/data/old/secret.key extensions/data/old/.env extensions/data/old/tls/client.txt`) {
		put(t, home, name, "omitted-file")
	}
	before := readTree(t, parent, false)
	output := filepath.Join(t.TempDir(), "profile")
	preview, err := Export(t.Context(), home, output, DryRun(true), DatabaseURL(url))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview wrote output")
	}
	if preview.ManagerID != "assistant" || preview.KBMode != "no-chats" || !preview.IncludeTodos || !preview.IncludeExtensionData || preview.Summary.OpenTodos != 2 || preview.Summary.KB["projects"].Entries != 1 || preview.Summary.KB["projects"].Copied != 2 || preview.Summary.KB["chats"].Copied != 0 {
		t.Fatal("bad preview")
	}
	result, err := Export(t.Context(), home, output, DatabaseURL(url))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(preview.Summary, result.Summary) || !slices.Equal(preview.Files, result.Files) {
		t.Fatal("preview differs from export")
	}
	files := readTree(t, output, true)
	checkBundle(t, files, result)
	if files["extensions/data/garden/safe.json"] != safeJSON {
		t.Error("rewrote safe extension data")
	}
	for name, want := range map[string]string{
		"profile/about.md": "About the owner", "profile/memory/MEMORY.md": "Keep it short", "profile/settings.json": "UTC", "profile/models.json": "default-model",
		"profile/ui-layout.json": "ocean", "profile/routines-watches.json": "Seasonal news", "profile/credentials-todo.md": "garden-login",
		"todos/open-todos.json": "Buy seeds", "kb/INVENTORY.md": "Summer garden", "kb/data/projects/plant/summary.md": "# Garden\n", "kb/data/recordings/one/minutes.md": "Minutes",
		"extensions/manifest.json": "green", "extensions/data/garden/list.json": "Watering", "extensions/data/garden/nested/entry.txt": "water plants",
	} {
		if !strings.Contains(files[name], want) {
			t.Errorf("%s lacks %q", name, want)
		}
	}
	for _, word := range strings.Fields(`manifest.json SHA-256 about.md memory/ settings.json models.json ui-layout.json routines-watches.json credentials-todo.md open-todos.json INVENTORY.md extensions/manifest.json conflicts confirmation native .search kb_search`) {
		if !strings.Contains(files["README.md"], word) {
			t.Errorf("guide lacks %q", word)
		}
	}
	if _, exists := files["kb/data/chats/group/messages/day.md"]; exists {
		t.Error("default included chats")
	}
	if _, err := Export(t.Context(), home, output, DatabaseURL(url)); !errors.Is(err, fs.ErrExist) {
		t.Error("existing bundle not protected")
	}
	archive := output + ".tar.gz"
	result, err = Export(t.Context(), home, archive, DatabaseURL(url), KBMode("all"))
	if err != nil {
		t.Fatal(err)
	}
	packed := readArchive(t, archive)
	checkBundle(t, packed, result)
	if packed["kb/data/chats/group/messages/day.md"] != "Chat archive" || result.Format != "tar.gz" {
		t.Fatal("missing KB chat")
	}
	result, err = Export(t.Context(), home, "", DatabaseURL(url), DryRun(true), KBMode("none"), IncludeTodos(false), IncludeExtensionData(false))
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.KB["chats"].Entries != 1 || result.Summary.OpenTodos != 0 || result.Summary.Directions != 0 {
		t.Fatal("wrong filtered statistics")
	}
	for _, file := range result.Files {
		if strings.HasPrefix(file.Path, "kb/data/") || strings.HasPrefix(file.Path, "extensions/data/") || strings.HasPrefix(file.Path, "todos/") {
			t.Error("opt-out ignored:", file.Path)
		}
	}
	if !maps.Equal(before, readTree(t, parent, false)) {
		t.Error("export changed a source file or directory")
	}
}

func TestIndependentAssistant(t *testing.T) {
	url := databaseFixture(t, `INSERT INTO settings(key,value) VALUES ('assistant','{"memory_dreaming":false}');
		ALTER TABLE subscriptions RENAME TO unused_subscriptions; ALTER TABLE pt_items RENAME TO unused_pt_items;`)
	home, dest := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	put(t, home, "hub.json", `not needed for an independent manager`)
	put(t, home, "managers/assistant/manager.json", `{"assistant":{"notes":"omitted-other"}}`)
	put(t, home, "data/projects/main/summary.md", "omitted-other")
	put(t, home, "extensions/data/extra/sample.txt", "omitted-other")
	config, err := json.Marshal(map[string]any{"id": "m-side", "database_url": url, "assistant": map[string]string{"notes": "Independent notes\n", "machine": "side-computer"}, "extensions": []any{map[string]any{"id": "extra", "env": map[string]string{"AUTH": "omitted-config"}}}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, home, "managers/m-side/manager.json", string(config))
	put(t, home, "managers/m-side/data/projects/side/summary.md", "Selected")
	put(t, home, "managers/m-side/extensions/data/extra/sample.txt", "Side data")
	output := filepath.Join(dest, "export")
	result, err := Export(t.Context(), home, output, ManagerID("m-side"))
	if err != nil {
		t.Fatal(err)
	}
	files := readTree(t, output, true)
	checkBundle(t, files, result)
	if result.ManagerID != "m-side" || !slices.Contains(result.Skipped, "subscriptions") || !slices.Contains(result.Skipped, "pt_items") || !slices.Contains(result.Skipped, "profile/memory") || files["profile/about.md"] != "Independent notes\n" || files["kb/data/projects/side/summary.md"] != "Selected" || files["extensions/data/extra/sample.txt"] != "Side data" {
		t.Fatal("incomplete independent profile")
	}
	for _, format := range []string{"dir", "tar.gz"} {
		link := filepath.Join(home, "managers/m-side/data/projects/side/leak.md")
		if err := os.Symlink(filepath.Join(home, "hub.json"), link); err != nil {
			t.Fatal(err)
		}
		if _, err := Export(t.Context(), home, filepath.Join(dest, "bad"), ManagerID("m-side"), Format(format)); err == nil {
			t.Fatal("followed escaping link")
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dest)
		if err != nil || len(entries) != 1 {
			t.Fatal("failed export left output behind")
		}
	}
}
