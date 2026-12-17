package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"slices"
	"strconv"
	"strings"
	"time"
)

var ciIssueURL = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/([1-9][0-9]*)\b`)

func (s *Service) deliveryGateForMode(ctx context.Context, mode assistantwire.CompletionMode) string {
	return taskapp.EffectiveDeliveryGate(s.deliveryGate(ctx), mode)
}

// reviewDelivery identifies the delivery inputs used outside the closure transaction.
type reviewDelivery struct {
	Gate             string                              `json:"gate,omitempty"`
	RepoRevision     *int64                              `json:"repo_revision,omitempty"`
	Stage            *db.TodoReviewStage                 `json:"stage,omitempty"`
	CompletionMode   assistantwire.CompletionMode        `json:"completion_mode,omitempty"`
	DeliverySnapshot bool                                `json:"delivery_snapshot,omitempty"`
	DeliveryPRs      []string                            `json:"delivery_prs,omitempty"`
	DeliveryIssues   []string                            `json:"delivery_issues,omitempty"`
	PRHeads          map[string]string                   `json:"pr_heads,omitempty"`
	OwnerAttestation *assistantwire.TodoOwnerAttestation `json:"owner_attestation,omitempty"`
	uncheckedPRs     []string                            // observations, stored in TaskReview.DeliveryVerification
}

func (p *reviewDelivery) guard(g db.TodoReviewGuard) db.TodoReviewGuard {
	if p != nil {
		g.RepoRevision, g.Stage, g.CheckCompletion = p.RepoRevision, p.Stage, p.checkCompletion
	}
	return g
}

func (p *reviewDelivery) checkCompletion(row db.TaskBriefRow, raw json.RawMessage) error {
	var settings Settings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return err
	}
	var brief taskBrief
	if len(row.Brief) > 0 {
		if err := json.Unmarshal(row.Brief, &brief.rec); err != nil {
			return err
		}
		if err := json.Unmarshal(row.State, &brief.st); err != nil {
			return err
		}
	}
	mode := brief.contract().CompletionMode
	if mode != p.CompletionMode || !taskapp.DeliveryGateCovers(p.Gate, taskapp.EffectiveDeliveryGate(deliveryGateOf(settings), mode)) {
		return db.ErrTodoDeliveryChanged
	}
	return nil
}

func observedDeliveryPRHeads(t Todo, prs []string) map[string]string {
	return taskapp.ObservedDeliveryPRHeads(prs, normalizePRKey, func(pr string) string {
		f, _ := todoObservedPRState(t, pr)
		return f.HeadOID
	})
}

func (s *Service) deliveryProof(ctx context.Context, t Todo, mode assistantwire.CompletionMode, revision *int64, prs, issues []string) (*reviewDelivery, error) {
	profile, ok := s.prefs.profile.Reload(ctx, s.store, withProfileDigest, s.logf)
	if !ok {
		return nil, errors.New("delivery settings could not be read; retry the review")
	}
	return &reviewDelivery{
		Gate:             taskapp.EffectiveDeliveryGate(deliveryGateOf(profile.Value()), mode),
		CompletionMode:   mode,
		RepoRevision:     revision,
		Stage:            &db.TodoReviewStage{PR: t.PRURL, PRs: slices.Clone(t.PRs)},
		DeliverySnapshot: true,
		DeliveryPRs:      taskapp.DeliverySnapshotKeys(prs, normalizePRKey),
		DeliveryIssues:   taskapp.DeliverySnapshotKeys(issues, strings.ToLower),
		PRHeads:          observedDeliveryPRHeads(t, prs),
	}, nil
}

func (s *Service) qualifyDelivery(ctx context.Context, t Todo) (*reviewDelivery, error) {
	brief, _ := s.committedBriefOfTodo(t.ID)
	mode := brief.CompletionModeNow
	links, issues, excluded, revision, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL)
	if err != nil {
		return nil, err
	}
	prs := deliveryPRURLs(t, links, excluded)
	proof, err := s.deliveryProof(ctx, t, mode, revision, prs, issues)
	if err != nil {
		return nil, err
	}
	gate := proof.Gate
	if gate == deliveryGateOff && !taskapp.RequiresDeliveryPR(mode) {
		return proof, nil
	}
	readonly, err := s.readonlyStage(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	// Read-only tasks without declared work/completion modes keep legacy PR-reference cleanup:
	// #33204 requires report_to_supervisor(kind=done, findings=[]) before acceptance, which stamps
	// Phase and makes hasTaskRuntime() true even on legacy research tasks.
	legacy := (!t.hasStructuredDelivery(brief) || (readonly && !brief.workModeDeclared() && !brief.CompletionModeNow.Valid() && t.WaitState == nil)) &&
		len(issues) == 0 && !slices.ContainsFunc(links, func(link repository.TaskLink) bool {
		return !stageMirrorsLink(t.PRURL, t.PRs, link)
	})
	if legacy {
		replacement, noPR, err := s.reportedTaskPR(ctx, t, t.PRURL)
		if err != nil {
			s.logf("task %s: delivery artifact recovery skipped: %v", t.ID, err)
		} else if (noPR && t.PRURL != "" && !excluded[normalizePRKey(t.PRURL)]) ||
			(replacement != "" && replacement != t.PRURL && !excluded[normalizePRKey(replacement)]) {
			if err := s.forgetTaskPR(ctx, t.ID, t.PRURL, replacement); err != nil {
				return nil, err
			}
			current, ok := s.todoNow(t.ID)
			if !ok || current.PRURL != replacement {
				return nil, db.ErrTodoDeliveryChanged
			}
			return s.qualifyDelivery(ctx, current)
		}
	}
	if taskapp.RequiresDeliveryPR(mode) && len(prs) == 0 {
		return nil, fmt.Errorf("task %s requires a delivery PR for %s; bind the actual delivery and retry task_review", t.ID, mode)
	}
	for _, pr := range prs {
		if err := s.verifyDeliveryPR(ctx, t.ID, pr, gate, mode); err != nil {
			if err == errReviewUnsupported {
				proof.uncheckedPRs = append(proof.uncheckedPRs, pr)
				recordFollowupWatchHint(ctx, pr, repository.PRFollowupWatchHostNotConnected, repository.PRFollowupReasonUnsupportedHost)
				continue
			}
			if state := taskapp.NotLiveState(err); state == deployUnverified {
				if att := s.liftingAttestation(t, proof); att != nil && taskapp.LiftableUnverified(mode, state, true, true) {
					proof.OwnerAttestation = att
					continue
				}
			}
			if legacy && pr == t.PRURL {
				if current, cleanupErr := s.tryForgetNonPR(ctx, t, err); cleanupErr != nil {
					return nil, cleanupErr
				} else if current != nil {
					return s.qualifyDelivery(ctx, *current)
				}
			}
			return nil, err
		}
	}
	if gate != deliveryGateOff {
		for _, issue := range issues {
			state, err := s.deliveryIssueState(ctx, issue)
			if err != nil || state == "" {
				return nil, s.deliveryUnavailable(ctx, t.ID, issue, cmp.Or(err, errors.New("unknown issue state")))
			}
			if !strings.EqualFold(state, "closed") {
				return nil, taskapp.IssueOpenError(t.ID, issue, state)
			}
		}
	}
	if err := s.checkLocalDelivery(ctx, t.ID, proof); err != nil {
		return nil, err
	}
	return proof, nil
}

type deliveryLookupError struct {
	error
	cause error
	owner error
}

func (err *deliveryLookupError) Unwrap() error { return err.cause }

func (s *Service) deliveryUnavailable(ctx context.Context, id, url string, cause error) error {
	var reason string
	if errors.Is(cause, errGitHubUnconfigured) || errors.Is(cause, errGitLabTokenUnreadable) || repository.IsHostNotConnectedError(cause) {
		reason = repository.PRFollowupReasonHostNotConnected
	} else if errors.Is(cause, errReviewUnsupported) {
		reason = repository.PRFollowupReasonUnsupportedHost
	}
	lang := s.lang(ctx)
	args := i18n.Args{"task": id, "pr": url, "reason": cause.Error()}
	if reason != "" {
		recordFollowupWatchHint(ctx, url, repository.PRFollowupWatchHostNotConnected, reason)
		args["guidance"] = i18n.Localize(errAcceptDeliveryHost, lang)
		return &deliveryLookupError{errors.New(i18n.T(lang, "assistant-reports.delivery_host_unavailable", args)), cause, errAcceptDeliveryHost}
	}
	return &deliveryLookupError{errors.New(i18n.T(lang, "assistant-reports.delivery_verification_unavailable", args)), cause, errAcceptDeliveryQuery}
}

func (s *Service) verifyDeliveryPR(ctx context.Context, id, pr, gate string, mode assistantwire.CompletionMode) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if match := ciPRURL.FindStringSubmatch(pr); match != nil && gate != deliveryGateOff {
		if gate == deliveryGateLive {
			result := s.checkPRDeployment(ctx, pr, true)
			if result.Err != nil {
				return s.deliveryUnavailable(ctx, id, pr, result.Err)
			}
			if result.NotMerged {
				return taskapp.NotLiveError(id, pr, deployUnmerged, nil)
			}
			if result.State == deployIn {
				if result.Merge == "" {
					return s.deliveryUnavailable(ctx, id, pr, errors.New("the deployment receipt has no confirmed upstream merge"))
				}
				return nil
			}
			if result.State != deployUnverified {
				return taskapp.NotLiveError(id, pr, result.State, nil)
			}
			if result.Merge != "" {
				return taskapp.CheckPRWithoutDeploymentTarget(id, pr, gate, mode, true)
			}
		}
		number, _ := strconv.Atoi(match[2])
		merged, _, err := s.forge().PRMerge(ctx, match[1], number)
		if err != nil {
			return s.deliveryUnavailable(ctx, id, pr, err)
		}
		return taskapp.CheckPRWithoutDeploymentTarget(id, pr, gate, mode, merged)
	}
	ctx = s.withTaskRepoMachine(ctx, id)
	if !ciPRURL.MatchString(pr) {
		wait, stop := providerCall(withProviderBudget(ctx))
		s.awaitProviders(wait)
		waitErr := wait.Err()
		stop()
		if waitErr != nil && !s.providersListed() {
			return s.deliveryUnavailable(ctx, id, pr, waitErr)
		}
	}
	host, _ := s.codeHostFor(ctx, pr)
	if host == nil {
		if err := ctx.Err(); err != nil {
			return s.deliveryUnavailable(ctx, id, pr, err)
		}
		return errReviewUnsupported
	}
	status, err := host.ReviewStatus(ctx, pr)
	if errors.Is(err, errReviewUnsupported) && !ciPRURL.MatchString(pr) {
		return errReviewUnsupported
	}
	if err != nil {
		return s.deliveryUnavailable(ctx, id, pr, err)
	}
	return taskapp.CheckReviewPR(id, pr, gate, mode, status)
}

// withUncheckedPRs records the acceptance-time observation even when the optional
// closeout report is absent or describes a different result.
func (p *reviewDelivery) withUncheckedPRs(report *assistantwire.DeliveryVerification, now time.Time) *assistantwire.DeliveryVerification {
	if p == nil || len(p.uncheckedPRs) == 0 {
		return report
	}
	result := assistantwire.DeliveryVerification{SchemaVersion: assistantwire.DeliveryVerificationSchemaVersion, CheckedAt: now}
	if report != nil {
		result = *report
		result.Checks = slices.Clone(report.Checks)
	}
	for _, pr := range p.uncheckedPRs {
		check := assistantwire.DeliveryCheck{Kind: assistantwire.DeliveryCheckPR, Status: assistantwire.DeliveryUnverified,
			Reason: repository.PRFollowupReasonHostNotConnected, URL: pr, Subject: pr, ObservedAt: now,
			Summary: "This code platform was not verified."}
		index := slices.IndexFunc(result.Checks, func(c assistantwire.DeliveryCheck) bool {
			return c.Kind == assistantwire.DeliveryCheckPR && normalizePRKey(c.URL) == normalizePRKey(pr)
		})
		if index < 0 {
			result.Checks = append(result.Checks, check)
		} else {
			result.Checks[index] = check
		}
	}
	return &result
}

func uncheckedDeliveryNotice(lang i18n.Lang, report *assistantwire.DeliveryVerification) string {
	if report == nil {
		return ""
	}
	var notice strings.Builder
	for _, check := range report.Checks {
		if check.Kind == assistantwire.DeliveryCheckPR && check.Status == assistantwire.DeliveryUnverified &&
			check.Reason == repository.PRFollowupReasonHostNotConnected {
			if host, ok := repository.RemoteHost(check.URL); ok {
				notice.WriteString(i18n.T(lang, "assistant-reports.delivery_host_not_connected", i18n.Args{"pr": check.URL, "host": host}))
			}
		}
	}
	return notice.String()
}

func acceptedDeliveryNotice(lang i18n.Lang, t Todo) string {
	if review := triageLatestReview(t.Supervision); review != nil && review.Verdict == reviewAccepted {
		return uncheckedDeliveryNotice(lang, review.DeliveryVerification)
	}
	return ""
}

// tryForgetNonPR checks whether a failing PR lookup on pr was actually a non-PR (e.g. an issue number saved as a PR);
// when confirmed, it drops the false PR record and returns the refreshed task for a new delivery check.
func (s *Service) tryForgetNonPR(ctx context.Context, t Todo, cause error) (*Todo, error) {
	pr := t.PRURL
	match := ciPRURL.FindStringSubmatch(pr)
	var unavailable *deliveryLookupError
	if match == nil || !errors.As(cause, &unavailable) || unavailable.owner == errAcceptDeliveryHost {
		return nil, nil
	}
	number, _ := strconv.Atoi(match[2])
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	isPR, err := s.forge().IsPR(cctx, match[1], number)
	cancel()
	if err != nil || isPR {
		return nil, nil
	}
	for _, previous := range t.PRs {
		if previous != pr {
			return nil, taskapp.EarlierPRReferenceError(t.ID)
		}
	}
	if err := s.forgetTaskPR(ctx, t.ID, pr, ""); err != nil {
		return nil, err
	}
	current, ok := s.todoNow(t.ID)
	if !ok {
		return nil, fmt.Errorf("task %s no longer exists", t.ID)
	}
	if current.PRURL == pr {
		return nil, fmt.Errorf("task %s: its non-PR record changed during verification; retry the review", t.ID)
	}
	// A concurrent, genuine delivery still has to pass the gate; reference history is not ownership proof.
	return &current, nil
}

func (s *Service) deliveryIssueState(ctx context.Context, url string) (string, error) {
	if match := ciIssueURL.FindStringSubmatch(url); match != nil {
		forge, ok := s.forge().(issueStateForge)
		if !ok {
			return "", errors.New("issue verification is unavailable")
		}
		number, _ := strconv.Atoi(match[2])
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return forge.IssueState(ctx, match[1], number)
	}
	host, ok := repository.RemoteHost(url)
	if !ok || s.repoExt == nil || slices.Contains(repository.BuiltinHosts, host) {
		return "", errReviewUnsupported
	}
	ctx, cancel := providerCall(withProviderBudget(ctx))
	defer cancel()
	s.awaitProviders(ctx)
	info, ok := s.repoExt.RepositoryProviderForHost(host)
	if !ok || info.State != repository.ProviderAvailable {
		return "", &repository.ProviderError{Code: "no_provider", Provider: host}
	}
	description, err := s.repoExt.RepositoryDescribe(ctx, info.ID, url)
	return description.State, err
}

// todoLinkedDeliveryRefs reads saved delivery PRs with their provenance and delivery issue URLs (#14050).
// referencePRs carries normalized keys so legacy stage tracking cannot re-add a reference PR to the gate.
func (s *Service) todoLinkedDeliveryRefs(ctx context.Context, id, pr string) (prs []repository.TaskLink, issues []string, referencePRs map[string]bool, revision *int64, err error) {
	store, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, nil, nil, nil, nil
	}
	set, err := store.TodoRepositories(ctx, id)
	if err == nil {
		referencePRs, err = s.prExclusions(ctx, id, set.Repositories)
	}
	if err != nil {
		s.logf("task %s: linked repository delivery status temporarily unverifiable: %v", id, err)
		return nil, nil, nil, nil, fmt.Errorf("%s", i18n.T(s.lang(ctx), "assistant-reports.delivery_verification_unavailable",
			i18n.Args{"task": id, "pr": cmp.Or(pr, id), "reason": fmt.Sprint(err)}))
	}
	prs, issues, _ = repository.LinkedDeliveryRefs(set.Repositories, normalizePRKey)
	return prs, issues, referencePRs, &set.Revision, nil
}

// otherReviewLink: link is a review request on a host other than GitHub.
func otherReviewLink(link string) bool {
	if link == "" || ciPRURL.MatchString(link) {
		return false
	}
	if prLink.FindString(link) == link {
		return true
	}
	_, parsed, err := repository.ParseTaskLink(link)
	return err == nil && parsed.Kind == "pull_request"
}
