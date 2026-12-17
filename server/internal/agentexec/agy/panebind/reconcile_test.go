package panebind

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func openTestBrain(dir, id string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.Join("brain", id)
	entry, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !entry.IsDir() {
		return nil, os.ErrNotExist
	}
	return root.OpenRoot(path)
}

func writeTestTranscript(t *testing.T, root, id, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, "brain", id, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProbeConversationAndClassifyCandidate(t *testing.T) {
	const (
		parentID  = "11111111-2222-4333-8444-555555555555"
		subSys    = "aaaaaaaa-1111-4222-8333-444444444441"
		subNoSrc  = "aaaaaaaa-1111-4222-8333-444444444442"
		subCort   = "aaaaaaaa-1111-4222-8333-444444444443"
		wakeUserS = "aaaaaaaa-1111-4222-8333-444444444444"
		subOther  = "aaaaaaaa-1111-4222-8333-444444444445"
		errSys    = "aaaaaaaa-1111-4222-8333-444444444446"
		normExp   = "bbbbbbbb-1111-4222-8333-444444444441"
		normEmp   = "bbbbbbbb-1111-4222-8333-444444444442"
		fullSub   = "cccccccc-1111-4222-8333-444444444441"
		emptyID   = "dddddddd-1111-4222-8333-444444444441"
		partID    = "dddddddd-1111-4222-8333-444444444442"
		missID    = "dddddddd-1111-4222-8333-444444444443"
		unrID     = "dddddddd-1111-4222-8333-444444444444"
		refChild  = "eeeeeeee-1111-4222-8333-444444444441"
	)
	root := t.TempDir()
	writeTestTranscript(t, root, subSys, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	writeTestTranscript(t, root, subNoSrc, TranscriptPath, `{"step_index":0,"type":"SYSTEM_MESSAGE","content":"Subagent prompt"}`+"\n")
	writeTestTranscript(t, root, subCort, TranscriptPath, `{"step_index":0,"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","source":"SYSTEM","content":"Subagent prompt"}`+"\n")
	writeTestTranscript(t, root, wakeUserS, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"SYSTEM","content":"Background wake input"}`+"\n")
	writeTestTranscript(t, root, subOther, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"SUBAGENT","content":"Delegated prompt"}`+"\n")
	writeTestTranscript(t, root, errSys, TranscriptPath, `{"step_index":0,"type":"ERROR_MESSAGE","source":"SYSTEM","error":"temporary error"}`+"\n")
	writeTestTranscript(t, root, normExp, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"User prompt"}`+"\n")
	writeTestTranscript(t, root, normEmp, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","content":"Minimal fixture"}`+"\n")
	writeTestTranscript(t, root, emptyID, TranscriptPath, "")
	writeTestTranscript(t, root, partID, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"still writing"}`)
	writeTestTranscript(t, root, fullSub, TranscriptPath, "")
	writeTestTranscript(t, root, fullSub, FullTranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	writeTestTranscript(t, root, refChild, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"child"}`+"\n")

	env := NewEnv(
		func(string) string { return root },
		func(_, parent string) (bool, map[string]bool) {
			if parent == parentID {
				return true, map[string]bool{refChild: true}
			}
			return false, nil
		},
		openTestBrain,
	)

	for _, tc := range []struct {
		name       string
		id         string
		wantKind   TranscriptKind
		wantSender string
	}{
		{"system_message_with_sender", subSys, TranscriptSubagent, parentID},
		{"system_message_without_source", subNoSrc, TranscriptSubagent, ""},
		{"cortex_system_message", subCort, TranscriptSubagent, ""},
		{"user_input_system_source_is_normal", wakeUserS, TranscriptNormal, ""},
		{"error_message_system_source_is_normal", errSys, TranscriptNormal, ""},
		{"user_input_subagent_source", subOther, TranscriptSubagent, ""},
		{"full_transcript_fallback", fullSub, TranscriptSubagent, parentID},
		{"normal_explicit_user", normExp, TranscriptNormal, ""},
		{"normal_empty_source", normEmp, TranscriptNormal, ""},
		{"empty_file", emptyID, TranscriptEmpty, ""},
		{"partial_line_without_newline", partID, TranscriptEmpty, ""},
		{"missing_transcript", missID, TranscriptMissing, ""},
	} {
		t.Run("probe/"+tc.name, func(t *testing.T) {
			kind, sender := env.ProbeConversationWithSender(root, tc.id)
			if kind != tc.wantKind || sender != tc.wantSender {
				t.Fatalf("ProbeConversationWithSender(%s) = (%v, %q), want (%v, %q)", tc.id, kind, sender, tc.wantKind, tc.wantSender)
			}
		})
	}

	if os.Geteuid() != 0 {
		unrFile := writeTestTranscript(t, root, unrID, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","content":"locked"}`+"\n")
		if err := os.Chmod(unrFile, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unrFile, 0o600) })
		if got := env.ProbeConversation(root, unrID); got != TranscriptUnreadable {
			t.Fatalf("ProbeConversation(unreadable) = %v, want %v", got, TranscriptUnreadable)
		}
		if got := env.ClassifyCandidate(root, parentID, unrID); got != CandidatePending {
			t.Fatalf("ClassifyCandidate(unreadable) = %v, want %v", got, CandidatePending)
		}
	}

	for _, tc := range []struct {
		name      string
		parent    string
		candidate string
		want      CandidateDecision
	}{
		{"subagent_header", parentID, subSys, CandidateSubagent},
		{"referenced_child", parentID, refChild, CandidateSubagent},
		{"missing_during_invoke_race", parentID, missID, CandidatePending},
		{"missing_without_invoke", normExp, missID, CandidateUnverified},
		{"empty_in_progress", parentID, emptyID, CandidatePending},
		{"partial_in_progress", parentID, partID, CandidatePending},
		{"system_sourced_wake", parentID, wakeUserS, CandidateNormal},
		{"normal_new_conversation", parentID, normExp, CandidateNormal},
	} {
		t.Run("classify/"+tc.name, func(t *testing.T) {
			if got := env.ClassifyCandidate(root, tc.parent, tc.candidate); got != tc.want {
				t.Fatalf("ClassifyCandidate(%s) = %v, want %v", tc.candidate, got, tc.want)
			}
		})
	}
}

func TestResolveSubagentParentAndClearedChains(t *testing.T) {
	const (
		parentID     = "11111111-4444-4444-8555-666666666660"
		childID      = "aaaaaaaa-4444-4444-8555-666666666661"
		grandchildID = "aaaaaaaa-4444-4444-8555-666666666662"
		cycleA       = "aaaaaaaa-4444-4444-8555-666666666663"
		cycleB       = "aaaaaaaa-4444-4444-8555-666666666664"
		clearedOld   = "aaaaaaaa-4444-4444-8555-666666666665"
		clearedChild = "aaaaaaaa-4444-4444-8555-666666666666"
		clearedGrand = "aaaaaaaa-4444-4444-8555-666666666667"
	)
	root := t.TempDir()
	writeTestTranscript(t, root, parentID, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Main"}`+"\n")
	writeTestTranscript(t, root, childID, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	writeTestTranscript(t, root, grandchildID, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", childID))
	writeTestTranscript(t, root, cycleA, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", cycleB))
	writeTestTranscript(t, root, cycleB, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", cycleA))
	writeTestTranscript(t, root, clearedChild, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", clearedOld))
	writeTestTranscript(t, root, clearedGrand, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", clearedChild))

	env := NewEnv(func(string) string { return root }, nil, openTestBrain)
	if got := env.ResolveSubagentParent(root, childID); got != parentID {
		t.Fatalf("ResolveSubagentParent(child) = %q, want %q", got, parentID)
	}
	if got := env.ResolveSubagentParent(root, grandchildID); got != parentID {
		t.Fatalf("ResolveSubagentParent(grandchild) = %q, want %q", got, parentID)
	}
	if got := env.ResolveSubagentParent(root, cycleA); got != "" {
		t.Fatalf("ResolveSubagentParent(cycle) = %q, want empty", got)
	}
	cleared := map[string]bool{clearedOld: true}
	if !env.IsSubagentOfCleared(clearedChild, cleared) || !env.IsSubagentOfCleared(clearedGrand, cleared) {
		t.Fatal("expected cleared subagent chain to be detected even when cleared parent transcript is missing")
	}
	if env.IsSubagentOfCleared(parentID, cleared) {
		t.Fatal("unrelated normal parent falsely flagged as cleared subagent")
	}
}

func TestReconcileReports(t *testing.T) {
	const (
		parentID    = "11111111-5555-4444-8555-666666666660"
		otherParent = "22222222-5555-4444-8555-666666666660"
		subA        = "aaaaaaaa-5555-4444-8555-666666666661"
		subB        = "aaaaaaaa-5555-4444-8555-666666666662"
		subNoSender = "aaaaaaaa-5555-4444-8555-666666666663"
		subRaceNew  = "aaaaaaaa-5555-4444-8555-666666666664"
		clearedOld  = "aaaaaaaa-5555-4444-8555-666666666665"
		clearedSub  = "aaaaaaaa-5555-4444-8555-666666666666"
		freshParent = "aaaaaaaa-5555-4444-8555-666666666667"
	)
	root := t.TempDir()
	writeTestTranscript(t, root, parentID, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Main"}`+"\n")
	writeTestTranscript(t, root, otherParent, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Other"}`+"\n")
	writeTestTranscript(t, root, subA, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	writeTestTranscript(t, root, subB, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	writeTestTranscript(t, root, subNoSender, TranscriptPath, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"Subagent without sender"}`+"\n")
	writeTestTranscript(t, root, clearedOld, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Cleared"}`+"\n")
	writeTestTranscript(t, root, clearedSub, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", clearedOld))
	writeTestTranscript(t, root, freshParent, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Fresh"}`+"\n")

	env := NewEnv(
		func(string) string { return root },
		func(_, parent string) (bool, map[string]bool) {
			if parent == parentID {
				return true, map[string]bool{subNoSender: true}
			}
			return false, nil
		},
		openTestBrain,
	)

	boundParent := NewBinding(parentID, true, RawReports{})

	// 1. herdr=subA, hook=parent (warm & cold): reconciles to parent and caches VerifiedFor.
	rep := NewRawReports(subA, parentID)
	for _, b := range []Binding{boundParent, {}} {
		next, result, _ := env.ReconcileReports(rep, b, nil)
		if result != parentID || !next.Verified() || next.VerifiedFor() != rep {
			t.Fatalf("herdr=subA, hook=parent (bound=%+v) = (%+v, %q)", b, next, result)
		}
	}

	// 2. herdr=subA, hook=subB (warm & cold): sibling subagents resolve to parent.
	sibRep := NewRawReports(subA, subB)
	for _, b := range []Binding{boundParent, {}} {
		next, result, _ := env.ReconcileReports(sibRep, b, nil)
		if result != parentID || !next.Verified() || next.VerifiedFor() != sibRep {
			t.Fatalf("herdr=subA, hook=subB (bound=%+v) = (%+v, %q)", b, next, result)
		}
	}

	// 3. Launch race: brand-new subagent missing transcript while bound to parent -> keeps parent, does not cache VerifiedFor.
	raceRep := NewRawReports(subRaceNew, parentID)
	raceNext, raceResult, raceKeep := env.ReconcileReports(raceRep, boundParent, nil)
	if raceResult != parentID || !raceKeep || raceNext.VerifiedFor() != (RawReports{}) {
		t.Fatalf("launch race = (%+v, %q, keep=%v), want unconfirmed keepBound on parent", raceNext, raceResult, raceKeep)
	}

	// 4. Cold bind with sender-less subagent in herdr + normal parent in hook.
	coldNext, coldResult, _ := env.ReconcileReports(NewRawReports(subNoSender, parentID), Binding{}, nil)
	if coldResult != parentID || !coldNext.Verified() {
		t.Fatalf("cold sender-less subagent = (%+v, %q), want parent", coldNext, coldResult)
	}

	// 5. Genuine disagreement between two normal conversations unbinds.
	disNext, disResult, _ := env.ReconcileReports(NewRawReports(otherParent, parentID), boundParent, nil)
	if disResult != "" || disNext.Conversation() != "" {
		t.Fatalf("genuine disagreement = (%+v, %q), want empty", disNext, disResult)
	}

	// 6. Cleared subagent in herdr does not block freshParent in hook.
	cleared := map[string]bool{clearedOld: true}
	afterNext, afterResult, _ := env.ReconcileReports(NewRawReports(clearedSub, freshParent), Binding{}, cleared)
	if afterResult != freshParent || !afterNext.Verified() {
		t.Fatalf("cleared subagent + freshParent = (%+v, %q), want freshParent", afterNext, afterResult)
	}

	// 7. Both reporters carry cleared subagents while already bound to freshParent -> keep bound.
	_, bothResult, bothKeep := env.ReconcileReports(NewRawReports(clearedSub, clearedSub), NewBinding(freshParent, true, RawReports{}), cleared)
	if bothResult != freshParent || !bothKeep {
		t.Fatalf("both cleared while bound = (%q, keep=%v), want keepBound freshParent", bothResult, bothKeep)
	}
}

func TestReconcileReportsWarmForeignSubagent(t *testing.T) {
	const (
		parentA         = "11111111-7777-4444-8555-666666666660"
		parentB         = "22222222-7777-4444-8555-666666666660"
		unwrittenB      = "33333333-7777-4444-8555-666666666660"
		subOfA          = "aaaaaaaa-7777-4444-8555-666666666661"
		subNoSender     = "aaaaaaaa-7777-4444-8555-666666666662"
		subOfB1         = "bbbbbbbb-7777-4444-8555-666666666661"
		subOfB2         = "bbbbbbbb-7777-4444-8555-666666666662"
		subOfUnwrittenB = "cccccccc-7777-4444-8555-666666666661"
	)
	root := t.TempDir()
	writeTestTranscript(t, root, parentA, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Parent A"}`+"\n")
	writeTestTranscript(t, root, parentB, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Parent B"}`+"\n")
	writeTestTranscript(t, root, subOfA, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentA))
	writeTestTranscript(t, root, subNoSender, TranscriptPath, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"Sender-less subagent"}`+"\n")
	writeTestTranscript(t, root, subOfB1, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentB))
	writeTestTranscript(t, root, subOfB2, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentB))
	writeTestTranscript(t, root, subOfUnwrittenB, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", unwrittenB))

	env := NewEnv(
		func(string) string { return root },
		func(_, parent string) (bool, map[string]bool) {
			if parent == parentA {
				return true, map[string]bool{subOfA: true}
			}
			if parent == parentB {
				return true, map[string]bool{subOfB1: true, subOfB2: true}
			}
			return false, nil
		},
		openTestBrain,
	)
	boundA := NewBinding(parentA, true, RawReports{})

	// 1. Single reporter reporting parentB's subagent switches warm pane from parentA to parentB.
	singleRep := NewRawReports(subOfB1, "")
	next, result, keep := env.ReconcileReports(singleRep, boundA, nil)
	if result != parentB || keep || !next.Verified() || next.VerifiedFor() != singleRep {
		t.Fatalf("warm single subOfB1 = (%+v, %q, keep=%v), want parentB verified without keepBound", next, result, keep)
	}

	// 2. Both reporters reporting sibling subagents of parentB switch warm pane to parentB.
	sibRep := NewRawReports(subOfB1, subOfB2)
	next, result, keep = env.ReconcileReports(sibRep, boundA, nil)
	if result != parentB || keep || !next.Verified() || next.VerifiedFor() != sibRep {
		t.Fatalf("warm sibling subOfB1/subOfB2 = (%+v, %q, keep=%v), want parentB verified without keepBound", next, result, keep)
	}

	// 3. Genuine disagreement: herdr reports subagent of parentB while hook reports parentA -> unbinds (matches cold bind).
	disRep := NewRawReports(subOfB1, parentA)
	next, result, keep = env.ReconcileReports(disRep, boundA, nil)
	if result != "" || keep || next.Conversation() != "" || next.VerifiedFor() != (RawReports{}) {
		t.Fatalf("warm disagreement subOfB1 vs parentA = (%+v, %q, keep=%v), want empty unbind", next, result, keep)
	}

	// 4. Unresolved foreign-sender subagent (parent not on disk yet) does not cache VerifiedFor.
	unresRep := NewRawReports(subOfUnwrittenB, "")
	next, result, keep = env.ReconcileReports(unresRep, boundA, nil)
	if result != parentA || !keep || next.VerifiedFor() != (RawReports{}) {
		t.Fatalf("unresolved foreign sender = (%+v, %q, keep=%v), want unconfirmed keepBound on parentA", next, result, keep)
	}

	// 5. Own subagent and sender-less subagent stay confirmed on parentA.
	for _, rep := range []RawReports{NewRawReports(subOfA, ""), NewRawReports(subNoSender, "")} {
		next, result, keep = env.ReconcileReports(rep, boundA, nil)
		if result != parentA || !keep || !next.Verified() || next.VerifiedFor() != rep {
			t.Fatalf("own/senderless subagent (%+v) = (%+v, %q, keep=%v), want confirmed parentA", rep, next, result, keep)
		}
	}
}

func TestInspectAndDecideSubagentHook(t *testing.T) {
	const (
		parentID    = "11111111-6666-4444-8555-666666666660"
		subA        = "aaaaaaaa-6666-4444-8555-666666666661"
		subB        = "aaaaaaaa-6666-4444-8555-666666666662"
		subNoSender = "aaaaaaaa-6666-4444-8555-666666666663"
	)
	root := t.TempDir()
	writeTestTranscript(t, root, parentID, TranscriptPath, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Main"}`+"\n")
	writeTestTranscript(t, root, subA, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	writeTestTranscript(t, root, subB, TranscriptPath, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	writeTestTranscript(t, root, subNoSender, TranscriptPath, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"No sender"}`+"\n")

	env := NewEnv(
		func(string) string { return root },
		func(_, parent string) (bool, map[string]bool) {
			if parent == parentID {
				return true, map[string]bool{subNoSender: true}
			}
			return false, nil
		},
		openTestBrain,
	)

	if act, _ := DecideSubagentHook(env.InspectHookSubagent(parentID, "", ""), parentID, "", ""); act != HookNormal {
		t.Fatalf("normal hook = %v, want HookNormal", act)
	}
	probeA := env.InspectHookSubagent(subA, parentID, parentID)
	if act, _ := DecideSubagentHook(probeA, subA, parentID, parentID); act != HookDrop {
		t.Fatalf("subagent with parent prev = %v, want HookDrop", act)
	}
	if act, p := DecideSubagentHook(env.InspectHookSubagent(subA, "", ""), subA, "", ""); act != HookSeedParent || p != parentID {
		t.Fatalf("cold pane subagent = (%v, %q), want HookSeedParent(%s)", act, p, parentID)
	}
	if act, p := DecideSubagentHook(env.InspectHookSubagent(subA, "", subA), subA, subA, subA); act != HookSeedParent || p != parentID {
		t.Fatalf("same-subagent upgrade = (%v, %q), want HookSeedParent(%s)", act, p, parentID)
	}
	probeCross := env.InspectHookSubagent(subB, "", subA)
	if !probeCross.PrevIsSubagent() {
		t.Fatalf("expected PrevIsSubagent=true, got %+v", probeCross)
	}
	if act, p := DecideSubagentHook(probeCross, subB, subA, subA); act != HookSeedParent || p != parentID {
		t.Fatalf("sibling upgrade = (%v, %q), want HookSeedParent(%s)", act, p, parentID)
	}
	if act, _ := DecideSubagentHook(probeCross, subB, parentID, subA); act != HookDrop {
		t.Fatalf("concurrent parent race = %v, want HookDrop", act)
	}
	probeNoSender := env.InspectHookSubagent(subNoSender, parentID, "")
	if !probeNoSender.IsSubagent() || probeNoSender.Parent() != parentID {
		t.Fatalf("sender-less subagent probe = %+v, want parent %s", probeNoSender, parentID)
	}
}
