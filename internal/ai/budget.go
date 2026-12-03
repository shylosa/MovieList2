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

func (c *Client) withModelBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := c.modelTimeout
	if timeout <= 0 {
		timeout = ModelTimeout
	}
	return context.WithTimeoutCause(ctx, timeout, errProviderTimeout)
}
