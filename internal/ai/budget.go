package ai

import (
	"context"
	"errors"
	"time"
)

const (
	ModelTimeout        = 30 * time.Second
	BatchTimeout        = 60 * time.Second
	RecognitionTimeout  = 180 * time.Second
	LocalizationTimeout = 60 * time.Second

	recognitionBaseTimeout         = 10 * time.Second
	recognitionFallbackBaseTimeout = 20 * time.Second
	recognitionPerItem             = 1500 * time.Millisecond
	recognitionMaxTimeout          = 25 * time.Second
	localizationBaseTimeout        = 8 * time.Second
	localizationPerItem            = 1000 * time.Millisecond
	localizationMaxTimeout         = 20 * time.Second
)

var (
	errProviderTimeout = errors.New("provider_timeout")
	errBatchDeadline   = errors.New("batch_deadline")
	errStageDeadline   = errors.New("stage_deadline")
)

type budgetDeadlines struct {
	stage, batch time.Time
}

type budgetKey struct{}
type attemptBudgetKey struct{}
type attemptTimeoutKey struct{}

type attemptBudgetSpec struct {
	operation string
	itemCount int
}

func withAttemptBudgetSpec(ctx context.Context, operation string, itemCount int) context.Context {
	return context.WithValue(ctx, attemptBudgetKey{}, attemptBudgetSpec{operation: operation, itemCount: itemCount})
}

func computeAttemptTimeout(operation string, itemCount int) time.Duration {
	n := max(1, itemCount)
	switch operation {
	case "localization", "metadata_repair":
		return min(localizationBaseTimeout+time.Duration(n)*localizationPerItem, localizationMaxTimeout)
	case "technical_slots":
		return min(recognitionFallbackBaseTimeout+time.Duration(n)*recognitionPerItem, recognitionMaxTimeout)
	default:
		return min(recognitionBaseTimeout+time.Duration(n)*recognitionPerItem, recognitionMaxTimeout)
	}
}

func clampTimeoutToBatch(computed time.Duration, now, batchDeadline time.Time) time.Duration {
	if batchDeadline.IsZero() {
		return computed
	}
	remaining := batchDeadline.Sub(now)
	if remaining <= 0 {
		return 0
	}
	return min(computed, remaining)
}

func WithStageBudget(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, errStageDeadline)
	deadline, _ := ctx.Deadline()
	return context.WithValue(ctx, budgetKey{}, budgetDeadlines{stage: deadline}), cancel
}

func WithBatchBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	budget, _ := ctx.Value(budgetKey{}).(budgetDeadlines)
	if !budget.batch.IsZero() {
		return ctx, func() {}
	}
	ctx, cancel := context.WithTimeoutCause(ctx, BatchTimeout, errBatchDeadline)
	budget.batch, _ = ctx.Deadline()
	return context.WithValue(ctx, budgetKey{}, budget), cancel
}

func BudgetReason(ctx context.Context) string {
	switch context.Cause(ctx) {
	case errProviderTimeout:
		return errProviderTimeout.Error()
	case errBatchDeadline:
		return errBatchDeadline.Error()
	case errStageDeadline:
		return errStageDeadline.Error()
	case context.DeadlineExceeded:
		return "deadline_exceeded"
	case context.Canceled:
		return "cancelled"
	default:
		return ""
	}
}

func remainingMillis(deadline time.Time) any {
	if deadline.IsZero() {
		return nil
	}
	return max(0, time.Until(deadline).Milliseconds())
}

// The named return is checked while the attempt is still live. Even a
// transport that returns a body after cancellation cannot publish that body.
func finishModelAttempt[T any](ctx context.Context, result *T, err *error) {
	if ctx.Err() != nil {
		var zero T
		*result, *err = zero, ctx.Err()
	}
}

func (c *Client) attemptTimeoutForContext(ctx context.Context) time.Duration {
	if c != nil && c.modelTimeout > 0 {
		return c.modelTimeout
	}
	if spec, ok := ctx.Value(attemptBudgetKey{}).(attemptBudgetSpec); ok {
		return computeAttemptTimeout(spec.operation, spec.itemCount)
	}
	return computeAttemptTimeout("recognition", 1)
}

func (c *Client) withModelBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	computed := c.attemptTimeoutForContext(ctx)
	budget, _ := ctx.Value(budgetKey{}).(budgetDeadlines)
	now := c.currentTime()
	effective := clampTimeoutToBatch(computed, now, budget.batch)
	ctx = context.WithValue(ctx, attemptTimeoutKey{}, effective)
	if !budget.batch.IsZero() && budget.batch.Sub(now) <= computed {
		if parentDeadline, ok := ctx.Deadline(); ok && !parentDeadline.After(budget.batch) {
			return ctx, func() {}
		}
		return context.WithDeadlineCause(ctx, budget.batch, errBatchDeadline)
	}
	return context.WithTimeoutCause(ctx, computed, errProviderTimeout)
}
