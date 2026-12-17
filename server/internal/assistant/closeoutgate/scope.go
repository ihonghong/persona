package closeoutgate

// DoneScope is the decided binding channel for one done_evidence disposition
// during a findings review. Fields stay unexported with accessors so the
// package adds no exported-field record.
type DoneScope struct {
	appendCriterion   bool
	markScoped        bool
	skipContradiction bool
}

// PlanDoneScope decides what the review write boundary should do with a
// done_evidence disposition:
//   - contradictory (a met:false check exists): the gap report owns it, so
//     the write loop skips the auto-scope mutation;
//   - next already a done_when criterion: record the supervisor check only;
//   - capacity remains: append the exact next action to done_when;
//   - done_when is full: bind the evidence to the finding (finding-scoped).
func PlanDoneScope(nextAlreadyScoped, capacityAvailable, contradictory bool) DoneScope {
	d := DoneScope{}
	switch {
	case contradictory:
		d.skipContradiction = true
	case nextAlreadyScoped:
	case capacityAvailable:
		d.appendCriterion = true
	default:
		d.markScoped = true
	}
	return d
}

// AppendCriterion reports whether the exact next action should be appended.
func (d DoneScope) AppendCriterion() bool { return d.appendCriterion }

// MarkScoped reports whether the evidence should be bound to the finding.
func (d DoneScope) MarkScoped() bool { return d.markScoped }

// Skip reports whether the mutation is left to the gap report.
func (d DoneScope) Skip() bool { return d.skipContradiction }
