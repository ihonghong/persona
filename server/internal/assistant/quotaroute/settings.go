package quotaroute

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SettingKey is the hub setting that holds the quota routing document.
const SettingKey = "assistant.quota_routing"

// Modes of quota routing.
const (
	ModeOff    = "off"    // the earlier chooser alone
	ModeShadow = "shadow" // the earlier chooser decides; the quota scorer's answer is recorded next to it
	ModeOn     = "on"     // the quota scorer decides
)

// settings is the assistant.quota_routing document. Every field is optional: one left out keeps the value it had.
type settings struct {
	Mode string `json:"mode,omitempty"`
	// Lambda is how strongly quota weighs against efficiency, 0 to 10.
	Lambda *float64 `json:"lambda,omitempty"`
	// UnlimitedExecutionScore and UnlimitedJudgmentScore are an unlimited pool's routing score for a tier of each
	// class, 0 to 100.
	UnlimitedExecutionScore *float64 `json:"unlimited_execution_score,omitempty"`
	UnlimitedJudgmentScore  *float64 `json:"unlimited_judgment_score,omitempty"`
	// QualityMinSamples (1 to 1000) and QualityFirstPass (0 to 1) are the quality hold's line; QualityHoldHours
	// (1 to 168) how long a hold lasts.
	QualityMinSamples *int     `json:"quality_min_samples,omitempty"`
	QualityFirstPass  *float64 `json:"quality_first_pass,omitempty"`
	QualityHoldHours  *int     `json:"quality_hold_hours,omitempty"`
	// AutoIncludeUnlimited lets an execution tier add healthy unlimited pools as candidates.
	AutoIncludeUnlimited *bool `json:"auto_include_unlimited,omitempty"`
}

// Config is quota routing as it runs: the mode, whether execution tiers add unlimited pools, and the scorer's
// numbers. DefaultConfig makes one and Edit changes it.
type Config struct {
	mode                 string
	autoIncludeUnlimited bool
	params               Params
}

// DefaultConfig is quota routing as shipped: shadow mode, so the earlier chooser still decides.
func DefaultConfig() Config {
	return Config{mode: ModeShadow, autoIncludeUnlimited: true, params: DefaultParams()}
}

// Mode is ModeOff, ModeShadow or ModeOn.
func (c Config) Mode() string { return c.mode }

// AutoIncludeUnlimited reports whether an execution tier adds healthy unlimited pools as candidates.
func (c Config) AutoIncludeUnlimited() bool { return c.autoIncludeUnlimited }

// Params are the scorer's numbers.
func (c Config) Params() Params { return c.params }

// Edit lays a settings document over the configuration: a field the document leaves out keeps its value. An unknown
// field or a value out of range is an error, and the configuration is then unchanged: a setting the owner writes is
// refused whole rather than half applied.
func (c Config) Edit(raw []byte) (Config, error) {
	s, err := parseSettings(raw)
	if err != nil {
		return c, err
	}
	if s.Mode != "" {
		c.mode = s.Mode
	}
	if s.Lambda != nil {
		c.params.lambda = *s.Lambda
	}
	if s.UnlimitedExecutionScore != nil {
		c.params.unlimitedExecution = *s.UnlimitedExecutionScore
	}
	if s.UnlimitedJudgmentScore != nil {
		c.params.unlimitedJudgment = *s.UnlimitedJudgmentScore
	}
	if s.QualityMinSamples != nil {
		c.params.qualityMinSamples = *s.QualityMinSamples
	}
	if s.QualityFirstPass != nil {
		c.params.qualityFirstPass = *s.QualityFirstPass
	}
	if s.QualityHoldHours != nil {
		c.params.qualityHoldFor = time.Duration(*s.QualityHoldHours) * time.Hour
	}
	if s.AutoIncludeUnlimited != nil {
		c.autoIncludeUnlimited = *s.AutoIncludeUnlimited
	}
	return c, nil
}

// document is the configuration as a settings document with every field stated.
func (c Config) document() settings {
	holdHours := int(c.params.qualityHoldFor / time.Hour)
	return settings{
		Mode: c.mode, Lambda: &c.params.lambda,
		UnlimitedExecutionScore: &c.params.unlimitedExecution, UnlimitedJudgmentScore: &c.params.unlimitedJudgment,
		QualityMinSamples: &c.params.qualityMinSamples, QualityFirstPass: &c.params.qualityFirstPass, QualityHoldHours: &holdHours,
		AutoIncludeUnlimited: &c.autoIncludeUnlimited,
	}
}

// Document is the configuration as the setting's JSON document, every field with its effective value: what a read of
// the setting shows and what a write stores.
func (c Config) Document() json.RawMessage {
	raw, _ := json.Marshal(c.document()) // numbers, a string and a boolean: it cannot fail
	return raw
}

// Changes lists the fields in which to differs from the configuration, as "field: before → after" joined by "; ".
// It is empty when the two are the same.
func (c Config) Changes(to Config) string {
	a, b := c.document(), to.document()
	var parts []string
	add := func(field string, before, after any) {
		if before != after {
			parts = append(parts, fmt.Sprintf("%s: %v → %v", field, before, after))
		}
	}
	add("mode", a.Mode, b.Mode)
	add("lambda", *a.Lambda, *b.Lambda)
	add("unlimited_execution_score", *a.UnlimitedExecutionScore, *b.UnlimitedExecutionScore)
	add("unlimited_judgment_score", *a.UnlimitedJudgmentScore, *b.UnlimitedJudgmentScore)
	add("quality_min_samples", *a.QualityMinSamples, *b.QualityMinSamples)
	add("quality_first_pass", *a.QualityFirstPass, *b.QualityFirstPass)
	add("quality_hold_hours", *a.QualityHoldHours, *b.QualityHoldHours)
	add("auto_include_unlimited", *a.AutoIncludeUnlimited, *b.AutoIncludeUnlimited)
	return strings.Join(parts, "; ")
}

// parseSettings reads and checks a settings document.
func parseSettings(raw []byte) (settings, error) {
	var s settings
	if len(bytes.TrimSpace(raw)) == 0 {
		return s, errors.New(SettingKey + " must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return settings{}, err
	}
	s.Mode = strings.TrimSpace(s.Mode)
	switch s.Mode {
	case "", ModeOff, ModeShadow, ModeOn:
	default:
		return settings{}, fmt.Errorf("mode must be %q, %q or %q", ModeOff, ModeShadow, ModeOn)
	}
	check := func(name string, v *float64, lo, hi float64) error {
		if v != nil && (!finite(*v) || *v < lo || *v > hi) {
			return fmt.Errorf("%s must be from %g to %g", name, lo, hi)
		}
		return nil
	}
	checkInt := func(name string, v *int, lo, hi int) error {
		if v != nil && (*v < lo || *v > hi) {
			return fmt.Errorf("%s must be from %d to %d", name, lo, hi)
		}
		return nil
	}
	return s, errors.Join(
		check("lambda", s.Lambda, 0, 10),
		check("unlimited_execution_score", s.UnlimitedExecutionScore, 0, 100),
		check("unlimited_judgment_score", s.UnlimitedJudgmentScore, 0, 100),
		check("quality_first_pass", s.QualityFirstPass, 0, 1),
		checkInt("quality_min_samples", s.QualityMinSamples, 1, 1000),
		checkInt("quality_hold_hours", s.QualityHoldHours, 1, 168),
	)
}
