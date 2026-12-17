// Package parkwaitguard classifies a supervisor's park prose that is really a wait on an external job (CI, Hive/batch,
// build, deploy, ticket, external script) and builds the watch guidance. It holds no state and runs nothing: the
// assistant root package calls it from the task_review admission path and from the unscheduled-wait nudge path
// (#33716). Keeping the classification and copy here keeps the assistant root package line-neutral.
//
//persona:layer library
package parkwaitguard

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/parkconsent"
)

// strongSystems name external systems that run jobs. A mention is itself enough: the wait is on that system,
// not on the supervisor's own schedule. Latin names match whole tokens.
var strongSystems = []string{
	"hive", "hadoop", "spark", "flink", "mapreduce", "yarn", "dorado", "airflow", "azkaban", "oozie",
	"dolphinscheduler", "dagster", "prefect", "jenkins", "github actions", "gitlab ci", "circleci", "circle ci",
	"teamcity", "buildkite", "azure pipelines", "codepipeline", "codebuild", "cloud build", "argo workflow",
	"tekton", "cicd", "jira", "servicenow", "external script", "external job", "external task",
	"external process", "external system",
	// Chinese external job systems and batch work.
	"跑批", "批处理", "流水线", "工单", "外部脚本", "外部作业", "外部任务", "外部系统", "数据任务", "调度任务",
	"定时任务", "离线任务", "数据管道", "构建任务", "部署任务", "发布任务", "编译任务", "数据开发",
}

// jobWords name a job-like activity. They only count inside a wait/active frame, so
// "our deployment queue is done for tonight; our next step can wait until morning" stays an internal delay:
// the first clause says the queue is done and the second waits on a clock, not on the deployment.
var jobWords = []string{
	"ci", "build", "deploy", "deployment", "release", "pipeline", "job", "batch", "workflow",
	"构建", "编译", "部署", "发布", "上线", "批次", "作业", "脚本",
}

// waitMarkers frame the job as the thing being waited for.
var waitMarkers = []string{
	"wait for", "waiting for", "waited for", "awaiting", "await ", "blocked on", "blocked by",
	"pending", "waiting on", "wait until", "waiting until", "wait till",
	"等待", "等", "待", "等候",
}

// activeMarkers frame a job as still running / unfinished.
var activeMarkers = []string{
	"still running", "in progress", "is running", "are running", "running", "not done", "not finished",
	"not complete", "has not finished", "yet to finish", "pending", "in flight", "ongoing",
	"还在跑", "还在运行", "仍在运行", "进行中", "没跑完", "未跑完", "未完成", "还没完成", "尚未完成", "等待中",
}

// terminalMarkers name an observed end/result state, which keeps a time-anchored clause about an external result.
var terminalMarkers = []string{
	"finish", "finished", "complete", "completed", "success", "succeeded", "pass", "passed", "green", "result",
	"完成", "结束", "跑完", "跑好", "通过", "成功", "结果", "就绪",
}

// timeScheduleMarkers name a clock/calendar slot the supervisor itself will act on later. A clause that only says
// "do the job tomorrow/morning/tonight" is an internal postponement, not a wait on an external system.
var timeScheduleMarkers = []string{
	"tomorrow", "tonight", "this morning", "this evening", "next week", "after lunch", "in the morning",
	"in the evening", "later today", "明天", "明早", "早上", "早晨", "上午", "中午", "下午", "傍晚", "晚上",
	"今晚", "夜里", "凌晨", "后天", "下周", "下周一", "本周", "周末", "一个小时后", "一小时后", "半小时后",
	"分钟后", "小时后", "点钟", "点左右",
}

// ExternalJobText reports whether any supplied prose field clearly names a wait on an external job or system. It is
// deliberately conservative: a generic word such as "deployment" only counts inside a wait/active frame in the same
// clause, and the caller additionally requires the date+internal shape before refusing.
func ExternalJobText(parts ...string) bool {
	text := strings.ToLower(strings.Join(parts, "\n"))
	if strings.TrimSpace(text) == "" {
		return false
	}
	for _, phrase := range strongSystems {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	for _, clause := range splitClauses(text) {
		if clauseHasJobWait(clause) {
			return true
		}
	}
	return false
}

// splitClauses splits prose into short clauses so a completed job in one clause cannot frame a clock wait in another.
func splitClauses(text string) []string {
	sep := func(r rune) bool {
		switch r {
		case '\n', '.', ';', '。', '；', '!', '？', '?', '，', ',':
			return true
		}
		return false
	}
	return strings.FieldsFunc(text, sep)
}

func clauseHasJobWait(clause string) bool {
	if !containsWordAny(clause, jobWords) {
		return false
	}
	// A clock/calendar slot the supervisor itself will act on ("run the deploy tomorrow morning") is its own
	// schedule, not a dependency on an external job. A terminal/result word alongside the time marker keeps it
	// external ("wait until the CI result after 10am").
	if containsAny(clause, timeScheduleMarkers) && !containsAny(clause, terminalMarkers) && !containsAny(clause, activeMarkers) {
		return false
	}
	// An active/unfinished frame names the job as still outstanding.
	if containsAny(clause, activeMarkers) {
		return true
	}
	// A wait frame makes the job the thing waited for. Completion words here describe the awaited terminal state
	// ("wait until the pipeline reports SUCCESS"), so they do not negate the wait; a finished clause with no wait
	// frame ("the deployment is done") falls through to false.
	return containsAny(clause, waitMarkers)
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// containsWordAny matches Latin job words on token boundaries (so "ci" does not match "service") while Chinese
// words use substring matching. jobWords are single tokens plus CJK terms.
func containsWordAny(s string, words []string) bool {
	tokens := latinTokens(s)
	for _, w := range words {
		if isCJK(w) {
			if strings.Contains(s, w) {
				return true
			}
			continue
		}
		if tokens[strings.ToLower(w)] {
			return true
		}
	}
	return false
}

func isCJK(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}

// latinTokens lowercases and splits on non-alphanumeric runs, keeping dotted/hyphenated identifiers as whole tokens.
func latinTokens(s string) map[string]bool {
	out := map[string]bool{}
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out[b.String()] = true
			b.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	return out
}

// MisrouteRefusal returns the actionable refusal for a task_review parked call that is really an external job wait
// but was shaped as an internal date delay, or an external_event without any observable binding. It returns "" when
// the call is a genuine internal delay or a properly bound external wait. All arguments are trimmed strings the
// root package already parsed; binding reports whether a concrete observable object exists (the root computes it
// from URL/deploy/watch/contact/... rather than from the evidence kind alone).
func MisrouteRefusal(waitingOn, evidenceKind, nextActor, reason, target, wake string, binding bool) string {
	waitingOn = strings.ToLower(strings.TrimSpace(waitingOn))
	evidenceKind = strings.ToLower(strings.TrimSpace(evidenceKind))
	nextActor = strings.ToLower(strings.TrimSpace(nextActor))
	externalProse := ExternalJobText(reason, target, wake)
	if waitingOn == "date" && nextActor == "internal" && externalProse {
		return DateInternalWatchGuidance()
	}
	// An external_event with no observable object is refused by evidence validation too; the guidance keeps the
	// "evidence.url" marker existing tests assert while pointing at the watch alternative.
	if waitingOn == "external_event" && evidenceKind == "external_event" && !binding {
		return ExternalEventWatchGuidance()
	}
	return ""
}

// InternalDateDelay is the pure predicate for the owner-consent path: a date park is the supervisor's own
// postponement unless it is an owner decision, an explicitly external wait, or a bound external object. It mirrors
// the root's internalParkDelay and lets the root delegate so its source lines stay neutral.
func InternalDateDelay(waitingOn, nextActor, reason string, hasExternalObject bool) bool {
	if !strings.EqualFold(strings.TrimSpace(waitingOn), "date") {
		return false
	}
	actor := strings.ToLower(strings.TrimSpace(nextActor))
	if actor == "owner" {
		return false
	}
	if parkconsent.UnconditionalInternalDelay(reason) {
		return true
	}
	if actor == "external" {
		return false
	}
	return !hasExternalObject || actor == "internal"
}

// ActiveBoundWake reports whether the task already owns a durable automatic wake, so the unscheduled-wait nudge
// must not push the supervisor to park again (#33716). The root package extracts these facts from Todo/reviews:
// a future explicit reminder, an active Agent-owned wait_until condition, or an active command watch on a park.
func ActiveBoundWake(remindFuture, agentWaitActive, watchActive bool) bool {
	return remindFuture || agentWaitActive || watchActive
}

// PrepareDateEvidence normalizes the fields an internal-delay consent needs before ordinary validation. It is the
// pure half of the root's prepareInternalDateEvidence: a named external date window keeps its strict contract and
// owner decisions stay on needs_user; only the supervisor's own date delay is filled with internal defaults.
// present reports whether evidence existed; the returned ok is false when the call must leave evidence untouched.
func PrepareDateEvidence(waitingOn, reason, kind, actor, target, wake string, present bool) (nKind, nActor, nTarget, nWake string, ok bool) {
	if waitingOn != "date" || present && kind != "" && kind != "date" {
		return kind, actor, target, wake, false
	}
	if strings.EqualFold(strings.TrimSpace(actor), "owner") {
		return kind, actor, target, wake, false
	}
	if strings.EqualFold(strings.TrimSpace(actor), "external") && !parkconsent.UnconditionalInternalDelay(reason) {
		return kind, actor, target, wake, false // Explicit external waits keep the admission check.
	}
	kind, actor = "date", "internal"
	if strings.TrimSpace(target) == "" {
		target = "the supervisor's own next step"
	}
	if strings.TrimSpace(wake) == "" {
		wake = parkconsent.ConsentWake
	}
	return kind, actor, target, wake, true
}

// DateInternalWatchGuidance is the refusal for the exact failure observed: date + internal around an external job.
func DateInternalWatchGuidance() string {
	return "parked is refused: waiting_on=date with evidence.next_actor=internal describes an external job wait, " +
		"not the supervisor's own scheduling delay, so it must not raise the owner postponement card. An external job " +
		"(CI, build, deploy, Hive/batch, pipeline, ticket or external script) is observed with a runnable watch; " +
		"record it as waiting_on=external_event with evidence.kind=watch instead. Example: " + WatchExample() +
		" Keep waiting_on=date + next_actor=internal only for the supervisor's own postponement with no external " +
		"system to observe."
}

// ExternalEventWatchGuidance tells a supervisor whose external_event has no URL/object how to bind a watch.
func ExternalEventWatchGuidance() string {
	return "parked is refused: evidence.url (the observable external object) is missing; external_event needs an " +
		"observable object (evidence.url, deploy_contains or a runnable watch). When the job has no public URL but a " +
		"command can report its status, use evidence.kind=watch. Example: " + WatchExample()
}

// WatchExample is the compact evidence.watch shape shown in tool errors.
func WatchExample() string {
	return `{"waiting_on":"external_event","until":"<RFC3339 outer bound>",` +
		`"evidence":{"kind":"watch","target":"<job or system name>","wake":"<observable terminal state, e.g. status SUCCESS>",` +
		`"next_actor":"external","watch":{"machine":"<computer id>","command":"<read-only command printing the job status>",` +
		`"trigger":"match","match":"SUCCESS","interval_s":300}}}`
}
