package subscriptions

import (
	"context"
	"database/sql"
	"errors"
)

// ApplyReportedPayment applies settlement evidence and returns an issue code for
// evidence needing operator attention. An empty issue means it was applied.
func ApplyReportedPayment(ctx context.Context, db *sql.DB, provider string, plans map[string]Plan, proof PaymentEvidence) (string, error) {
	plan := plans[proof.Product]
	if proof.PeriodEnd.IsZero() {
		product, retained, err := RetainedPlan(ctx, db, provider, proof.SubscriptionID)
		switch {
		case err == nil && product != proof.Product:
			return "evidence_mismatch", nil
		case err == nil:
			plan = retained
		case !errors.Is(err, ErrNotFound):
			return "", err
		}
		if !plan.Valid() {
			return "unsupported", nil
		}
		proof.PeriodEnd = plan.End(proof.PeriodStart)
	}
	_, err := ApplyPayment(ctx, db, provider, plan, proof)
	return reportOutcome(err)
}

// ApplyReportedAgreement resolves a missing SKU against the retained agreement.
func ApplyReportedAgreement(ctx context.Context, db *sql.DB, provider string, plans map[string]Plan, proof AgreementEvidence) (string, error) {
	if proof.Product == "" {
		product, _, err := RetainedPlan(ctx, db, provider, proof.SubscriptionID)
		if errors.Is(err, ErrNotFound) {
			return "owner_unavailable", nil
		}
		if err != nil {
			return "", err
		}
		proof.Product = product
	}
	_, err := ApplyAgreement(ctx, db, provider, plans[proof.Product], proof)
	return reportOutcome(err)
}

func reportOutcome(err error) (string, error) {
	switch {
	case errors.Is(err, ErrOwnerUnavailable):
		return "owner_unavailable", nil
	case errors.Is(err, ErrConflict), errors.Is(err, ErrForbidden):
		return "evidence_mismatch", nil
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrPlanUnavailable):
		return "unsupported", nil
	default:
		return "", err
	}
}
