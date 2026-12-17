package node

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

const (
	agyProfileDir      = "agy-profiles"
	agyProfileRegistry = "profiles.json"
	agyProfileSource   = proto.AgyProfileSource
	agyProfilePrefix   = "agy@"
)

var agyProfileID = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

type agyProfile struct {
	ID          string    `json:"id"`
	DisplayName string    `json:"display_name"`
	Enabled     bool      `json:"enabled"`
	Priority    int       `json:"priority"`
	CreatedAt   time.Time `json:"created_at"`
}

func validAgyProfileID(id string) bool {
	return agyProfileID.MatchString(id) && id != "default" && id != "native"
}

func validAgyProfileName(name string) bool {
	return len(name) <= 128 && !strings.ContainsAny(name, "@\r\n\t\x00")
}

func validNodeLauncherName(name string) bool {
	id, profile := strings.CutPrefix(name, agyProfilePrefix)
	if profile {
		return validAgyProfileID(id)
	}
	return shellcmd.NameRe.MatchString(name)
}

func agyProfileScope(id string) string { return proto.AgyProfileUsageSource(proto.AgyProfileID(id)) }

func openAgyProfileRegistry(home string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(home) {
		return nil, errors.New("agy-profile: an absolute home directory is required")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	persona, err := openAgyProfileDir(root, ".persona", create)
	if err != nil {
		return nil, err
	}
	defer persona.Close()
	return openAgyPrivateDir(persona, agyProfileDir, create)
}

func openAgyProfileDir(parent *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	disk, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !disk.IsDir() {
		return nil, errors.New("agy-profile: expected a directory without symlinks")
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if opened, err := dir.Stat("."); err != nil || !os.SameFile(disk, opened) {
		dir.Close()
		return nil, errors.New("agy-profile: directory changed during access")
	}
	return dir, nil
}

func readAgyProfiles(root *os.Root) ([]agyProfile, error) {
	info, err := root.Lstat(agyProfileRegistry)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || osproc.PosixFileMode && info.Mode().Perm() != 0o600 {
		return nil, errors.New("agy-profile: registry must be a regular file with mode 0600")
	}
	data, err := root.ReadFile(agyProfileRegistry)
	if err != nil {
		return nil, err
	}
	var profiles []agyProfile
	if err := json.Unmarshal(data, &profiles); err != nil {
		return nil, errors.New("agy-profile: invalid registry")
	}
	seen := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		if !validAgyProfileID(profile.ID) || !validAgyProfileName(profile.DisplayName) || seen[profile.ID] {
			return nil, errors.New("agy-profile: invalid registry entry")
		}
		seen[profile.ID] = true
	}
	return profiles, nil
}

func writeAgyProfiles(root *os.Root, profiles []agyProfile) error {
	return writeAgyProfileFile(root, agyProfileRegistry, profiles)
}

func writeAgyProfileFile(root *os.Root, name string, value any) error {
	stage := "." + name + ".tmp"
	if err := root.Remove(stage); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(stage)
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	err = enc.Encode(value)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return root.Rename(stage, name)
}

func lockAgyProfiles(root *os.Root, name string) (*os.File, error) {
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("agy-profile: invalid registry lock")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return link.LockFileHandle(filepath.Join(root.Name(), name), false)
}

// AddAgyProfile registers a profile and prepares its private HOME.
func AddAgyProfile(home, id, name string, priority int) error {
	if !validAgyProfileID(id) {
		return errors.New("agy-profile: invalid profile ID")
	}
	name = cmp.Or(strings.TrimSpace(name), id)
	if !validAgyProfileName(name) {
		return errors.New("agy-profile: display name must be a label without an email address")
	}
	root, err := openAgyProfileRegistry(home, true)
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := lockAgyProfiles(root, ".profiles.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	profiles, err := readAgyProfiles(root)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(profiles, func(p agyProfile) bool { return p.ID == id }) {
		return profile.ErrExists
	}
	if err := prepareAgyProfileHome(root, home, id, true); err != nil {
		return err
	}
	profiles = append(profiles, agyProfile{
		ID: id, DisplayName: name, Enabled: true, Priority: priority, CreatedAt: time.Now().UTC(),
	})
	return writeAgyProfiles(root, profiles)
}

// RemoveAgyProfile unregisters a profile. Purge also removes its local data.
func RemoveAgyProfile(home, id string, purge bool) error {
	var cleanup func(*os.Root, string) error
	if purge {
		cleanup = func(root *os.Root, id string) error { return root.RemoveAll(id) }
	}
	return removeAgyProfile(home, id, func(id string) error { return drainLocalAgyProfile(home, id) }, cleanup, purge)
}

func removeAgyProfile(home, id string, drain func(string) error, cleanup func(*os.Root, string) error, allowUnregistered bool) error {
	if !validAgyProfileID(id) {
		return errors.New("agy-profile: invalid profile ID")
	}
	root, err := openAgyProfileRegistry(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return profile.ErrNotFound
	}
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := lockAgyProfiles(root, ".profiles.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	profiles, err := readAgyProfiles(root)
	if err != nil {
		return err
	}
	var clean func() error
	if cleanup != nil {
		clean = func() error { return cleanup(root, id) }
	}
	return profile.ApplyRemove(
		profiles, id, allowUnregistered,
		func() (bool, error) {
			_, err := root.Lstat(id)
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return err == nil, err
		},
		func() (io.Closer, error) { return lockAgyProfiles(root, id+".login.lock") },
		func(p agyProfile) string { return p.ID },
		func(p agyProfile) bool { return p.Enabled },
		func(p *agyProfile) { p.Enabled = false },
		func(next []agyProfile) error { return writeAgyProfiles(root, next) },
		drain, clean,
	)
}

func loadAgyProfiles(home string) ([]agyProfile, error) {
	root, err := openAgyProfileRegistry(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readAgyProfiles(root)
}

func (n *Node) withAgyProfileLaunchers(list []proto.Launcher) []proto.Launcher {
	profiles, err := loadAgyProfiles(n.home)
	if err != nil || len(profiles) == 0 {
		return list
	}
	slices.SortFunc(profiles, func(a, b agyProfile) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.ID, b.ID))
	})
	out := slices.DeleteFunc(slices.Clone(list), func(l proto.Launcher) bool {
		return strings.HasPrefix(l.Name, agyProfilePrefix)
	})
	for _, profile := range profiles {
		if profile.Enabled {
			out = append(out, proto.Launcher{
				Name: agyProfilePrefix + profile.ID, Agent: agyAgent, Source: agyProfileSource,
				DisplayName: profile.DisplayName, ProfileID: proto.AgyProfileID(profile.ID), IsolationMode: "file",
				QuotaScope: agyProfileScope(profile.ID), Assistant: true, SupervisionPolicy: true, ModelRun: true,
			})
		}
	}
	return out
}

// WriteAgyProfileStatus writes registry metadata and a digest of the sign-in for one or all profiles.
func WriteAgyProfileStatus(home, id string, asJSON bool, out io.Writer) error {
	profiles, err := loadAgyProfiles(home)
	if err != nil {
		return err
	}
	return writeAgyProfileStatus(home, id, asJSON, out, profiles)
}
