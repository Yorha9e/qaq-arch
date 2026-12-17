package kprofile

import commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"

// ToProto converts an immutable knowledge-profile snapshot to the common
// protobuf contract. Slice and map values are copied so the returned message
// cannot mutate the source snapshot.
func (s *Snapshot) ToProto() *commonv1.KnowledgeProfileSnapshot {
	if s == nil {
		return nil
	}
	return &commonv1.KnowledgeProfileSnapshot{
		SchemaVersion:   s.SchemaVersion,
		ProfileId:       s.ProfileID,
		ProfileVersion:  s.ProfileVersion,
		ConfigHash:      s.ConfigHash,
		TenantId:        s.TenantID,
		ProjectId:       s.ProjectID,
		VisibleFields:   cloneStrings(s.VisibleFields),
		HiddenFields:    cloneStrings(s.HiddenFields),
		ProtectedFields: cloneStrings(s.ProtectedFields),
		FieldMappings:   cloneStringMap(s.FieldMappings),
		StatusMapping:   cloneStringMap(s.StatusMapping),
		Timeline: &commonv1.TimelineConfig{
			Enabled:        s.Timeline.Enabled,
			UseForCredit:   s.Timeline.UseForCredit,
			EntityKey:      cloneStrings(s.Timeline.EntityKey),
			DistanceSource: s.Timeline.DistanceSource,
			EventTypes:     cloneStrings(s.Timeline.EventTypes),
			CoverageField:  s.Timeline.CoverageField,
			DistanceBands:  distanceBandsToProto(s.Timeline.DistanceBands),
		},
		Liveness: &commonv1.LivenessConfig{
			RuleVersion:         s.Liveness.RuleVersion,
			Priority:            cloneStrings(s.Liveness.Priority),
			StableRequiresHuman: s.Liveness.StableRequiresHuman,
			Rules:               cloneStringMap(s.Liveness.Rules),
		},
		Credit: &commonv1.CreditBindings{
			Formula:        s.Credit.Formula,
			FreshSource:    s.Credit.FreshSource,
			AuthSource:     s.Credit.AuthSource,
			ScopeSource:    s.Credit.ScopeSource,
			AnchorSource:   s.Credit.AnchorSource,
			ConflictSource: s.Credit.ConflictSource,
		},
		Defaults: &commonv1.Defaults{
			MissingCoverage: s.Defaults.MissingCoverage,
			UnknownFresh:    s.Defaults.UnknownFresh,
		},
		Compatibility: &commonv1.CompatibilityConfig{
			LegacySync: s.Compatibility.LegacySync,
		},
	}
}

func distanceBandsToProto(bands []DistanceBand) []*commonv1.DistanceBand {
	if bands == nil {
		return nil
	}
	result := make([]*commonv1.DistanceBand, len(bands))
	for index, band := range bands {
		result[index] = &commonv1.DistanceBand{
			Max:        int32(band.Max),
			Multiplier: band.Multiplier,
		}
	}
	return result
}
