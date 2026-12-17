package program

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
	portable "github.com/nwverse/persona/server/extensions/mail"
)

type recoverySource struct {
	accounts []MailAccount
	discover func(context.Context, string) ([]string, error)
	list     func(context.Context, ListOptions) (*ListResult, error)
	body     func(context.Context) (*MailMessage, error)
}

func (s *recoverySource) ListAccounts() ([]MailAccount, error) { return s.accounts, nil }
func (s *recoverySource) IntakeMailboxes(ctx context.Context, id string) ([]string, error) {
	return s.discover(ctx, id)
}
func (s *recoverySource) OpenArchive(cursor string) mailwire.Archive {
	return recoveryReader{portable.NewArchive(cursor, s.list, time.Now()), s.body}
}

type recoveryReader struct {
	*portable.Archive
	body func(context.Context) (*MailMessage, error)
}

func (r recoveryReader) GetMessage(ctx context.Context, _ string, _ uint32, _ string) (*MailMessage, error) {
	if r.body != nil {
		return r.body(ctx)
	}
	return &MailMessage{}, nil
}

func TestArchiveHealthAcrossPages(t *testing.T) {
	var rotation archiveRotation
	now := time.Now()
	refused := true
	boxes := []string{"INBOX", "Notes"}
	s := &recoverySource{
		accounts: []MailAccount{{ID: "alpha"}},
		discover: func(context.Context, string) ([]string, error) {
			if refused {
				return nil, mailwire.ErrLoginRefused
			}
			return boxes, nil
		},
		list: func(context.Context, ListOptions) (*ListResult, error) {
			now = now.Add(archiveSoftBudget)
			return &ListResult{Messages: []MailSummary{{UID: 4}}}, nil
		},
	}
	cursor := ""
	poll := func() mailwire.Changes {
		t.Helper()
		out, err := rotation.collect(t.Context(), s, cursor, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		cursor = out.Next
		return out
	}
	failed := poll()
	if !slices.Contains(failed.Notes, mailwire.SyncNote{Stage: "archive_account", Account: "alpha", Code: "login_refused"}) {
		t.Fatal(failed.Notes)
	}
	refused = false
	first := poll()
	second := poll()
	if !first.More || len(first.Batches) != 1 || len(second.Batches) != 1 {
		t.Fatalf("pages: %+v %+v", first, second)
	}
	for _, stage := range []string{"archive_summaries", "archive_gap", "archive_account"} {
		healthy := mailwire.SyncNote{Stage: stage, Account: "alpha"}
		if slices.Contains(first.Notes, healthy) || !slices.Contains(second.Notes, healthy) {
			t.Fatalf("%s: %v then %v", stage, first.Notes, second.Notes)
		}
	}
	// Coverage is consumed once. A later failure also discards partial coverage.
	third := poll()
	refused = true
	poll()
	refused = false
	fourth := poll()
	healthy := mailwire.SyncNote{Stage: "archive_account", Account: "alpha"}
	if slices.Contains(third.Notes, healthy) || slices.Contains(fourth.Notes, healthy) {
		t.Fatal("stale coverage cleared a new failure")
	}
	boxes = []string{"INBOX"}
	poll()
	if len(rotation.accounts["alpha"].folders) != 1 {
		t.Fatal("removed folder retained")
	}
	s.accounts = nil
	poll()
	if len(rotation.accounts) != 0 {
		t.Fatal("removed account retained")
	}
}

func TestArchiveDiscoveryRotatesPastTimeouts(t *testing.T) {
	var rotation archiveRotation
	now := time.Now()
	s := &recoverySource{
		accounts: []MailAccount{{ID: "alpha"}, {ID: "beta"}, {ID: "gamma"}, {ID: "delta"}},
		discover: func(_ context.Context, id string) ([]string, error) {
			if id != "delta" {
				now = now.Add(networkTimeout)
				return nil, context.DeadlineExceeded
			}
			return []string{"INBOX", "Notes"}, nil
		},
		list: func(_ context.Context, o ListOptions) (*ListResult, error) {
			if o.AccountID != "delta" {
				t.Fatalf("retried failed discovery for %s", o.AccountID)
			}
			return &ListResult{Messages: []MailSummary{{UID: 5}}}, nil
		},
	}
	cursor := ""
	for range 2 {
		out, err := rotation.collect(t.Context(), s, cursor, func() time.Time { return now })
		if err != nil || !out.More {
			t.Fatalf("page: %+v %v", out, err)
		}
		cursor = out.Next
	}
	var uids map[string]uint32
	if json.Unmarshal([]byte(cursor), &uids) != nil || uids["delta"] != 5 || uids[portable.FolderKey("delta", "Notes")] != 5 {
		t.Fatalf("healthy account starved: %s", cursor)
	}
}

func TestArchiveCachedFolderTimeoutIsolated(t *testing.T) {
	for _, mode := range []string{"first", "gap", "lock"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				service := &Service{now: time.Now, intake: make(map[string]*intakeEntry)}
				for _, id := range []string{"alpha", "beta"} {
					service.intake[id] = &intakeEntry{boxes: []string{"INBOX", "Notes"}, expires: time.Now().Add(intakeTTL)}
				}
				lock := service.accountLock("alpha")
				if !lock.tryAcquire() {
					t.Fatal("cannot hold account lock")
				}
				defer lock.release()
				var reads []string
				s := &recoverySource{accounts: []MailAccount{{ID: "alpha"}, {ID: "beta"}}, discover: service.IntakeMailboxes,
					list: func(ctx context.Context, o ListOptions) (*ListResult, error) {
						if o.BeforeUID == 0 {
							reads = append(reads, portable.FolderKey(o.AccountID, o.Mailbox))
						}
						if o.AccountID == "alpha" {
							switch mode {
							case "lock":
								return nil, lock.acquire(ctx)
							case "gap":
								if o.BeforeUID == 0 {
									return &ListResult{Messages: []MailSummary{{UID: 9}}}, nil
								}
							}
							return nil, context.DeadlineExceeded
						}
						return &ListResult{Messages: []MailSummary{{UID: 4}}}, nil
					}}
				start := time.Now()
				out, err := CollectArchive(t.Context(), s, `{"alpha":9,"alpha#f":1,"alpha#h":8}`)
				if err != nil || out.Failure != "timeout" || len(out.Batches) != 2 || !slices.Equal(reads, []string{"alpha", "beta", portable.FolderKey("beta", "Notes")}) {
					t.Fatalf("reads %v page %+v err %v", reads, out, err)
				}
				if mode == "lock" && (time.Since(start) <= 0 || time.Since(start) >= archiveSoftBudget) {
					t.Fatalf("lock wait %v", time.Since(start))
				}
			})
		})
	}
}

func TestArchiveBudgetAtFinalFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &recoverySource{accounts: []MailAccount{{ID: "alpha"}},
			discover: func(context.Context, string) ([]string, error) { return []string{"INBOX"}, nil },
			list: func(context.Context, ListOptions) (*ListResult, error) {
				return &ListResult{Messages: []MailSummary{{UID: 6, Snippet: "summary"}}}, nil
			},
			body: func(ctx context.Context) (*MailMessage, error) { <-ctx.Done(); return nil, ctx.Err() },
		}
		out, err := CollectArchive(t.Context(), s, "")
		if err != nil || out.More || len(out.Batches) != 1 || out.Next != `{"alpha":6}` {
			t.Fatalf("final folder: %+v %v", out, err)
		}
		for _, n := range out.Notes {
			if n.Stage == "archive_body" {
				t.Fatalf("spurious body observation: %+v", n)
			}
		}
	})
	now := time.Now()
	s := &recoverySource{accounts: []MailAccount{{ID: "alpha"}},
		discover: func(context.Context, string) ([]string, error) { return []string{"INBOX"}, nil },
		list: func(context.Context, ListOptions) (*ListResult, error) {
			now = now.Add(archiveSoftBudget)
			return &ListResult{Messages: []MailSummary{{UID: 6}}}, nil
		},
	}
	out, err := new(archiveRotation).collect(t.Context(), s, "{", func() time.Time { return now })
	if err != nil || out.More || out.Next != `{"alpha":6}` {
		t.Fatalf("rebuild: %+v %v", out, err)
	}
}

func TestArchiveInterruptedFolderLeadsNextPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boxes := []string{"INBOX", "Notes", "Orders", "Projects", "Travel"}
		var reads, interrupted []string
		s := &recoverySource{
			accounts: []MailAccount{{ID: "alpha"}},
			discover: func(context.Context, string) ([]string, error) { return boxes, nil },
			list: func(ctx context.Context, o ListOptions) (*ListResult, error) {
				reads = append(reads, o.Mailbox)
				select {
				case <-time.After(10 * time.Second):
					return &ListResult{Messages: []MailSummary{{UID: 7}}}, nil
				case <-ctx.Done():
					interrupted = append(interrupted, o.Mailbox)
					return nil, ctx.Err()
				}
			},
		}
		var rotation archiveRotation
		first, err := rotation.collect(t.Context(), s, "", time.Now)
		healthy := mailwire.SyncNote{Stage: "archive_account", Account: "alpha"}
		if err != nil || !first.More || len(first.Batches) != 4 || !slices.Equal(reads, boxes) || !slices.Equal(interrupted, []string{"Travel"}) || slices.Contains(first.Notes, healthy) {
			t.Fatalf("first page: reads %v interrupted %v notes %v error %v", reads, interrupted, first.Notes, err)
		}
		reads = nil
		second, err := rotation.collect(t.Context(), s, first.Next, time.Now)
		if err != nil || len(reads) == 0 || reads[0] != "Travel" || len(second.Batches) != 1 || !slices.Contains(second.Notes, healthy) {
			t.Fatalf("second page: reads %v interrupted %v notes %v error %v", reads, interrupted, second.Notes, err)
		}
		var uids map[string]uint32
		if err := json.Unmarshal([]byte(second.Next), &uids); err != nil {
			t.Fatal(err)
		}
		for _, box := range boxes {
			if uids[portable.FolderKey("alpha", box)] != 7 {
				t.Fatalf("missing checkpoint for %s: %s", box, second.Next)
			}
		}
	})
}

func TestArchiveBodyLoginRefusalStopsIMAPFolderReads(t *testing.T) {
	var reads []string
	s := &recoverySource{
		accounts: []MailAccount{{ID: "alpha"}},
		discover: func(context.Context, string) ([]string, error) { return []string{"INBOX", "Notes"}, nil },
		list: func(_ context.Context, o ListOptions) (*ListResult, error) {
			reads = append(reads, o.Mailbox)
			return &ListResult{Messages: []MailSummary{{UID: 3}}}, nil
		},
		body: func(context.Context) (*MailMessage, error) { return nil, hostError(portable.ErrLoginRefused) },
	}
	out, err := CollectArchive(t.Context(), s, "")
	if err != nil || out.Failure != "login_refused" || !slices.Equal(reads, []string{"INBOX"}) || len(out.Batches) != 1 {
		t.Fatalf("reads %v failure %q batches %d error %v", reads, out.Failure, len(out.Batches), err)
	}
}
