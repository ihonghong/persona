// Package askvalidation aggregates every independent ask_user argument check so a model fixes all of them in one
// retry instead of walking a fail-fast chain. It is pure argument validation: no store, clock source or session
// state. The assistant root package keeps only the parsing entry point and the stateful gates around it.
//
//persona:layer library
package askvalidation

import (
	"errors"
	"strings"
)

// finding is one independently reportable validation problem. text preserves the exact message older callers and
// tests matched on; err carries the typed error when one exists (for example an i18n Message or the stale-schema
// wrapper), so classification and localization keep working through an aggregate.
type finding struct {
	text string
	err  error
}

// Report collects all findings for one call. A single finding is returned verbatim by Err so existing message text
// and exact-equality assertions are unchanged; several findings render together with the mode hint.
type Report struct {
	findings []finding
	hint     string
}

// NewReport starts an empty report.
func NewReport(hint string) *Report { return &Report{hint: hint} }

// Add appends an error as one finding.
func (r *Report) Add(err error) {
	if err == nil {
		return
	}
	r.findings = append(r.findings, finding{text: err.Error(), err: err})
}

// AddText appends a plain-text finding.
func (r *Report) AddText(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	r.findings = append(r.findings, finding{text: text, err: errors.New(text)})
}

// AddErrors appends externally collected errors (the decision-brief gate).
func (r *Report) AddErrors(errs []error) {
	for _, err := range errs {
		r.Add(err)
	}
}

// Combine merges the parser report with the independent decision-brief findings and returns the single error the
// tool gives the model. The mode hint is attached whenever more than one problem remains; a lone problem keeps its
// original error verbatim. It is the one place the two validation stages are joined, so the whole retry contract is
// testable without the Service.
func Combine(r *Report, briefErrs []error) error {
	if r == nil {
		r = NewReport("")
	}
	r.AddErrors(briefErrs)
	return r.Err()
}

// CombineBrief is the brief-only path: the argument parser was clean, but the owner-decision brief gate failed. It
// always renders the aggregate with the mode hint so the call's required combination is stated even for one gate.
func CombineBrief(hint string, briefErrs []error) error {
	r := NewReport(hint)
	r.AddErrors(briefErrs)
	return r.ErrAggregated()
}

// Len reports the number of findings.
func (r *Report) Len() int {
	if r == nil {
		return 0
	}
	return len(r.findings)
}

// Err builds the error the tool returns. Nil when there is no finding. One finding is returned as its original error;
// several become an AggregateError that lists every item and the current mode's required combination.
func (r *Report) Err() error {
	if r == nil || len(r.findings) == 0 {
		return nil
	}
	if len(r.findings) == 1 {
		return r.findings[0].err
	}
	return &AggregateError{findings: append([]finding(nil), r.findings...), hint: r.hint}
}

// ErrAggregated always returns the aggregate form with the mode hint, even for one finding. The brief-only gate uses
// it because a missing decision brief needs the current mode's required combination stated explicitly; the parser's
// single-finding path keeps Err's verbatim return to preserve exact text contracts.
func (r *Report) ErrAggregated() error {
	if r == nil || len(r.findings) == 0 {
		return nil
	}
	return &AggregateError{findings: append([]finding(nil), r.findings...), hint: r.hint}
}

// AggregateError lists every problem in one error. Unwrap exposes the leaf errors so errors.Is/As (including the
// stale-schema classification and i18n messages) still reach them. Its fields stay unexported: it is a transport for
// a rendered message and leaf errors, not a record the domain counts.
type AggregateError struct {
	findings []finding
	hint     string
}

func (e *AggregateError) Error() string {
	var b strings.Builder
	b.WriteString("ask_user arguments are invalid; fix every item below in this single retry:\n")
	for _, f := range e.findings {
		b.WriteString(strings.TrimSpace(f.text))
		b.WriteByte('\n')
	}
	if strings.TrimSpace(e.hint) != "" {
		b.WriteString(strings.TrimSpace(e.hint))
	}
	return strings.TrimRight(b.String(), "\n")
}

// Unwrap returns the leaf errors for errors.Is/As traversal.
func (e *AggregateError) Unwrap() []error {
	out := make([]error, 0, len(e.findings))
	for _, f := range e.findings {
		if f.err != nil {
			out = append(out, f.err)
		}
	}
	return out
}
