package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) autoFreshSegmentPolicyFor(saved *assistantwire.AutoFreshSegmentPatch) (segmentrotate.Policy, error) {
	cfg, err := readAutoFreshSegmentConfig(s.repositoryConfig)
	if err != nil {
		return segmentrotate.Policy{}, err
	}
	if saved != nil {
		cfg = cfg.WithSettings(*saved)
	}
	return cfg.Resolve(), cfg.Validate()
}

func (s *Service) autoFreshSegmentView(saved *assistantwire.AutoFreshSegmentPatch) *assistantwire.AutoFreshSegmentSettings {
	p, err := s.autoFreshSegmentPolicyFor(saved)
	if err != nil {
		return nil
	}
	return &assistantwire.AutoFreshSegmentSettings{
		AutoFreshSegmentValues: settings.FreshSegmentValues(p),
		IdleMinutesDefault:     segmentrotate.DefaultIdleMinutes, IdleMinutesMax: segmentrotate.MaxIdleMinutes,
		IdleMinutesMin:        segmentrotate.MinIdleMinutes,
		MinCompactionsDefault: segmentrotate.DefaultMinCompactions, MinCompactionsMax: segmentrotate.MaxMinCompactions,
		MaxItemsDefault: segmentrotate.DefaultMaxItems, MaxItemsMax: segmentrotate.MaxItemsLimit,
		MaxTokensDefault: segmentrotate.DefaultMaxTokens, MaxTokensMax: segmentrotate.MaxTokensLimit,
	}
}

func (s *Service) applyAutoFreshSegment(v *Settings, patch assistantwire.AutoFreshSegmentPatch) (segmentrotate.Policy, error) {
	if saved := v.AutoFreshSegment; saved != nil {
		patch.Enabled = cmp.Or(patch.Enabled, saved.Enabled)
		patch.IdleMinutes = cmp.Or(patch.IdleMinutes, saved.IdleMinutes)
		patch.MinCompactions = cmp.Or(patch.MinCompactions, saved.MinCompactions)
		patch.MaxItems = cmp.Or(patch.MaxItems, saved.MaxItems)
		patch.MaxTokens = cmp.Or(patch.MaxTokens, saved.MaxTokens)
	}
	p, err := s.autoFreshSegmentPolicyFor(&patch)
	if err != nil {
		return p, fmt.Errorf("%w: %v", settings.ErrAutoFreshSegmentPatch, err)
	}
	v.AutoFreshSegment = &patch
	return p, nil
}

func (s *Service) autoFreshSegmentSetting(actions []string) ownSetting {
	return ownSetting{
		Setting:   settings.ManagerEntry(settings.AutoFreshSegmentKey, actions),
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_auto_fresh_segment") },
		get: func(ctx context.Context) (string, error) {
			p, err := s.autoFreshSegmentPolicyFor(s.settings(ctx).AutoFreshSegment)
			return string(reversibleSettingJSON(settings.FreshSegmentValues(p))), err
		},
		set: s.setAutoFreshSegment,
	}
}

func (s *Service) setAutoFreshSegment(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	patch, err := settings.DecodeAutoFreshSegmentPatch(raw)
	if err != nil {
		return nil, err
	}
	v := s.settings(ctx)
	before, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	if err != nil {
		return nil, err
	}
	after, err := s.applyAutoFreshSegment(&v, patch)
	if err != nil {
		return nil, err
	}
	describe := func(l i18n.Lang, p segmentrotate.Policy) string {
		return i18n.T(l, "assistant-settings_tool.describe_auto_fresh_segment", i18n.Args{
			"state":   i18n.T(l, map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}[p.Enabled()]),
			"minutes": p.IdleMinutes(), "count": p.MinCompactions(),
			"items": p.MaxItems(), "tokens": p.MaxTokens(),
		})
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return idleRotationChangeText(l, "auto_fresh_segment", describe(l, before), describe(l, after))
		},
		apply: func(ctx context.Context) (string, error) {
			_, err := s.updateSettings(ctx, func(v *Settings) error {
				current, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
				if err != nil {
					return err
				}
				if settings.FreshSegmentValues(current) != settings.FreshSegmentValues(before) {
					return i18n.Err("assistant-settings_tool.auto_fresh_segment_changed")
				}
				_, err = s.applyAutoFreshSegment(v, patch)
				return err
			})
			if err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return i18n.T(s.lang(ctx), "assistant-settings_tool.auto_fresh_segment_saved"), nil
		},
	}, nil
}
