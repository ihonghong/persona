package settings

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
)

const ProfileKey = "assistant"

var ErrProfileConflict = i18n.Err("extension-status.settings_moved")

// RevisionStore checks all expected rows in the transaction that writes the values. PutSettings alone cannot do this.
// A stale revision returns false, nil. For write errors, only db.SettingsRollbackError proves nothing committed;
// a disconnected adapter may not have received the transaction result.
type RevisionStore interface {
	platform.Store
	SettingWithRevision(context.Context, string, any) (int64, bool, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

func Conditional(st platform.Store) bool {
	_, ok := st.(RevisionStore)
	return ok
}

// WaitForWrite orders the next read after an unacknowledged COMMIT on this row. Comparing
// one expected-only key waits for its writer (including a first insert at revision zero).
// Match and mismatch both allow a fresh read; a lock or transport error does not.
func WaitForWrite(ctx context.Context, st platform.Store, key string, before int64) error {
	rs, ok := st.(RevisionStore)
	if !ok {
		return errors.New("cannot establish the outcome of the settings write")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, _, err := rs.CompareSettingsRevisions(ctx, map[string]int64{key: before}, nil)
	return err
}

// DigestStore holds the attention digest outside the JSON profile. The two can change independently.
type DigestStore interface {
	SettingsWithAttentionDigest(context.Context, string, any) (*int, error)
	PutAttentionDigest(context.Context, int) error
	PutSettingsWithAttentionDigest(context.Context, map[string]any, int) error
}

// ReadProfile returns the digest that goes with the profile it decoded. A manager without a database has no rows.
func ReadProfile(ctx context.Context, st platform.Store, out any) (*int, error) {
	if st == nil {
		return nil, nil
	}
	if att, ok := st.(DigestStore); ok {
		return att.SettingsWithAttentionDigest(ctx, ProfileKey, out)
	}
	_, err := st.Setting(ctx, ProfileKey, out)
	return nil, err
}

// ReadDigest reads only the separate override; it must not replace the JSON profile an edit just committed.
func ReadDigest(ctx context.Context, st platform.Store) (*int, error) {
	if att, ok := st.(DigestStore); ok {
		return att.SettingsWithAttentionDigest(ctx, ProfileKey, &struct{}{})
	}
	return nil, nil
}

// ProfileEdit binds an edit, including any side rows, to the store and profile revision that supplied its input.
type ProfileEdit struct {
	store    platform.Store
	revision int64
	guards   map[string]int64
}

func (w ProfileEdit) Store() platform.Store { return w.store }
func (w ProfileEdit) Revision() int64       { return w.revision }

// ReadForEdit does not use the local cache. Production reads the profile, revision and digest in one snapshot.
func ReadForEdit(ctx context.Context, st platform.Store, out any) (ProfileEdit, *int, error) {
	w := ProfileEdit{store: st, guards: make(map[string]int64)}
	rs, ok := st.(RevisionStore)
	if !ok {
		digest, err := ReadProfile(ctx, st, out)
		return w, digest, err
	}
	if combined, ok := rs.(interface {
		SettingsWithAttentionDigestRevision(context.Context, string, any) (int64, *int, error)
	}); ok {
		rev, digest, err := combined.SettingsWithAttentionDigestRevision(ctx, ProfileKey, out)
		w.revision = rev
		return w, digest, err
	}
	rev, _, err := rs.SettingWithRevision(ctx, ProfileKey, out)
	w.revision = rev
	if err != nil {
		return w, nil, err
	}
	digest, err := ReadDigest(ctx, st)
	return w, digest, err
}

func checked(saved bool, err error) error {
	if err == nil && !saved {
		return ErrProfileConflict
	}
	return err
}

func (w ProfileEdit) ReadGuarded(ctx context.Context, key string, out any) error {
	if w.store == nil {
		return errors.New("no database on this hub")
	}
	if store, ok := w.store.(RevisionStore); ok {
		revision, _, err := store.SettingWithRevision(ctx, key, out)
		if err != nil {
			return err
		}
		return w.ExpectRevision(key, revision)
	}
	_, err := w.store.Setting(ctx, key, out)
	return err
}

// ExpectRevision also fences a side row observed before a slow operation began.
func (w ProfileEdit) ExpectRevision(key string, revision int64) error {
	if previous, read := w.guards[key]; read && previous != revision {
		return ErrProfileConflict
	}
	w.guards[key] = revision
	return nil
}

func (w ProfileEdit) expected() map[string]int64 {
	expected := make(map[string]int64, len(w.guards)+1)
	for key, revision := range w.guards {
		expected[key] = revision
	}
	expected[ProfileKey] = w.revision
	return expected
}

func (w ProfileEdit) CheckGuards(ctx context.Context) error {
	if len(w.guards) == 0 {
		return nil
	}
	return w.Put(ctx, nil)
}

// Put checks even an expected-only profile row, e.g. when an archive edit writes just the archive book.
func (w ProfileEdit) Put(ctx context.Context, values map[string]any) error {
	if rs, ok := w.store.(RevisionStore); ok {
		_, saved, err := rs.CompareSettingsRevisions(ctx, w.expected(), values)
		return checked(saved, err)
	}
	if w.store != nil && len(values) == 1 {
		for key, value := range values {
			return w.store.PutSetting(ctx, key, value)
		}
	}
	if batch, ok := w.store.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return batch.PutSettings(ctx, values)
	}
	return errors.New("profile changes need atomic settings storage")
}

func (w ProfileEdit) PutWithDigest(ctx context.Context, values map[string]any, digest *int) error {
	if digest == nil {
		return w.Put(ctx, values)
	}
	if Conditional(w.store) {
		if st, ok := w.store.(interface {
			CompareSettingsWithAttentionDigest(context.Context, map[string]int64, map[string]any, int) (bool, error)
		}); ok {
			return checked(st.CompareSettingsWithAttentionDigest(ctx, w.expected(), values, *digest))
		}
	} else if st, ok := w.store.(DigestStore); ok {
		if len(values) == 0 {
			return st.PutAttentionDigest(ctx, *digest)
		}
		return st.PutSettingsWithAttentionDigest(ctx, values, *digest)
	}
	return errors.New("attention preferences need the assistant manager database")
}
