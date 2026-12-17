package ai

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"movielist-app/internal/utils"

	"google.golang.org/genai"
)

const (
	transientCooldownBase      = 3 * time.Minute
	transientCooldownEscalated = 6 * time.Minute
	providerTransientCooldown  = 3 * time.Minute
	rateLimitDefaultCooldown   = 90 * time.Second
	minRetryAfter              = 1 * time.Second
	maxRetryAfter              = 10 * time.Minute
)

type failureKind int

const (
	failureNone failureKind = iota
	failureServerError
	failureTransientGateway
	failureRateLimit
	failureModelUnavailable
	failureAuth
)

type modelKey struct {
	provider string
	model    string
}

type providerHealth struct {
	disabled                   bool
	disableReason              string
	apiKey                     string
	apiKeySeen                 bool
	cooldownUntil              time.Time
	reason                     string
	consecutiveTransientModels []string
}

type modelHealth struct {
	disabled             bool
	reason               string
	cooldownUntil        time.Time
	consecutiveTransient int
}

// circuitBreaker tracks per-provider and per-model health/cooldowns across all AI
// operations within a session. It is safe for concurrent use.
type circuitBreaker struct {
	mu        sync.Mutex
	providers map[string]*providerHealth
	models    map[modelKey]*modelHealth
}

type cascadeCandidate struct {
	provider string
	model    string
}

type candidateDecision struct {
	allowed             bool
	permanentlyDisabled bool
	cooldownUntil       time.Time
	scope               string
	reason              string
}

type responseMetaKey struct{}

// responseMeta captures HTTP status and Retry-After header from SDK/HTTP transports.
type responseMeta struct {
	mu         sync.Mutex
	status     int
	retryAfter string
}

func withResponseMeta(ctx context.Context) (context.Context, *responseMeta) {
	meta := &responseMeta{}
	return context.WithValue(ctx, responseMetaKey{}, meta), meta
}

func (m *responseMeta) record(resp *http.Response) {
	if m == nil || resp == nil {
		return
	}
	m.mu.Lock()
	m.status = resp.StatusCode
	m.retryAfter = resp.Header.Get("Retry-After")
	m.mu.Unlock()
}

func (m *responseMeta) snapshot() (int, string) {
	if m == nil {
		return 0, ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status, m.retryAfter
}

type metaRoundTripper struct {
	base http.RoundTripper
}

func (t metaRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if resp != nil {
		if meta, ok := req.Context().Value(responseMetaKey{}).(*responseMeta); ok {
			meta.record(resp)
		}
	}
	return resp, err
}

// providerHTTPError preserves safe provider error strings while retaining HTTP status and Retry-After.
type providerHTTPError struct {
	provider   string
	status     int
	retryAfter string
	message    string
}

func (e *providerHTTPError) Error() string { return e.message }

type providerTimeoutError struct {
	provider string
	err      error
}

func (e *providerTimeoutError) Error() string   { return e.provider + ": network timeout" }
func (e *providerTimeoutError) Unwrap() error   { return e.err }
func (e *providerTimeoutError) Timeout() bool   { return true }
func (e *providerTimeoutError) Temporary() bool { return true }

func canonicalModelName(provider, model string) string {
	trimmed := strings.TrimSpace(model)
	if provider == "gemini" {
		return strings.TrimPrefix(trimmed, "models/")
	}
	return trimmed
}

func (b *circuitBreaker) ensureMapsLocked() {
	if b.providers == nil {
		b.providers = make(map[string]*providerHealth)
	}
	if b.models == nil {
		b.models = make(map[modelKey]*modelHealth)
	}
}

func (b *circuitBreaker) ensureProviderLocked(provider string) *providerHealth {
	b.ensureMapsLocked()
	p, ok := b.providers[provider]
	if !ok {
		p = &providerHealth{}
		b.providers[provider] = p
	}
	return p
}

func (b *circuitBreaker) ensureModelLocked(provider, model string) *modelHealth {
	b.ensureMapsLocked()
	key := modelKey{provider: provider, model: canonicalModelName(provider, model)}
	m, ok := b.models[key]
	if !ok {
		m = &modelHealth{}
		b.models[key] = m
	}
	return m
}

func (b *circuitBreaker) syncProviderKey(provider, apiKey string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.ensureProviderLocked(provider)
	if p.apiKeySeen && p.apiKey != apiKey {
		p.disabled = false
		p.disableReason = ""
		p.cooldownUntil = time.Time{}
		p.reason = ""
		p.consecutiveTransientModels = nil
		for k := range b.models {
			if k.provider == provider {
				delete(b.models, k)
			}
		}
	}
	p.apiKey = apiKey
	p.apiKeySeen = true
}

func (b *circuitBreaker) check(provider, model, apiKey string, now time.Time) candidateDecision {
	b.syncProviderKey(provider, apiKey)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.statusLocked(provider, model, now)
}

func (b *circuitBreaker) statusLocked(provider, model string, now time.Time) candidateDecision {
	b.ensureMapsLocked()
	p := b.providers[provider]
	m := b.models[modelKey{provider: provider, model: canonicalModelName(provider, model)}]

	if p != nil && p.disabled {
		return candidateDecision{permanentlyDisabled: true, scope: "provider", reason: p.disableReason}
	}
	if m != nil && m.disabled {
		return candidateDecision{permanentlyDisabled: true, scope: "model", reason: m.reason}
	}

	var pUntil, mUntil time.Time
	if p != nil && p.cooldownUntil.After(now) {
		pUntil = p.cooldownUntil
	}
	if m != nil && m.cooldownUntil.After(now) {
		mUntil = m.cooldownUntil
	}
	if !pUntil.IsZero() && (mUntil.IsZero() || !pUntil.Before(mUntil)) {
		return candidateDecision{cooldownUntil: pUntil, scope: "provider", reason: p.reason}
	}
	if !mUntil.IsZero() {
		return candidateDecision{cooldownUntil: mUntil, scope: "model", reason: m.reason}
	}
	return candidateDecision{allowed: true}
}

func (b *circuitBreaker) selectHalfOpenProbe(candidates []cascadeCandidate, quotaLocked bool, now time.Time) (cascadeCandidate, time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var best cascadeCandidate
	var bestExpiry time.Time
	found := false
	for _, cand := range candidates {
		if cand.provider == "gemini" && quotaLocked {
			continue
		}
		st := b.statusLocked(cand.provider, cand.model, now)
		if st.permanentlyDisabled || st.allowed || st.cooldownUntil.IsZero() {
			continue
		}
		if !found || st.cooldownUntil.Before(bestExpiry) {
			best = cand
			bestExpiry = st.cooldownUntil
			found = true
		}
	}
	return best, bestExpiry, found
}

func (b *circuitBreaker) recordSuccess(provider, model string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.ensureProviderLocked(provider)
	if !p.disabled {
		p.cooldownUntil = time.Time{}
		p.reason = ""
		p.consecutiveTransientModels = nil
	}
	m := b.ensureModelLocked(provider, model)
	m.disabled = false
	m.reason = ""
	m.cooldownUntil = time.Time{}
	m.consecutiveTransient = 0
}

func (b *circuitBreaker) disableModel(provider, model, reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.ensureModelLocked(provider, model)
	m.disabled = true
	m.reason = reason
	m.cooldownUntil = time.Time{}
	m.consecutiveTransient = 0
}

func (b *circuitBreaker) clearDisabledModels(provider string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, m := range b.models {
		if (provider == "" || k.provider == provider) && m.disabled {
			m.disabled = false
			m.reason = ""
		}
	}
}

type cooldownEvent struct {
	scope           string
	provider        string
	model           string
	reason          string
	cooldown        time.Duration
	sessionDisabled bool
	consecutive     int
}

func (b *circuitBreaker) recordFailure(provider, model string, kind failureKind, reason, retryAfter string, now time.Time) []cooldownEvent {
	if kind == failureNone {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.ensureProviderLocked(provider)
	m := b.ensureModelLocked(provider, model)
	canon := canonicalModelName(provider, model)
	var events []cooldownEvent

	switch kind {
	case failureAuth:
		p.disabled = true
		p.disableReason = reason
		p.cooldownUntil = time.Time{}
		p.consecutiveTransientModels = nil
		events = append(events, cooldownEvent{
			scope: "provider", provider: provider, reason: reason, sessionDisabled: true,
		})
	case failureModelUnavailable:
		m.disabled = true
		m.reason = reason
		m.cooldownUntil = time.Time{}
		m.consecutiveTransient = 0
		p.consecutiveTransientModels = nil
		events = append(events, cooldownEvent{
			scope: "model", provider: provider, model: model, reason: reason, sessionDisabled: true,
		})
	case failureRateLimit:
		d := parseRetryAfter(retryAfter, now)
		until := now.Add(d)
		if until.After(m.cooldownUntil) {
			m.cooldownUntil = until
		}
		m.reason = reason
		m.consecutiveTransient = 0
		p.consecutiveTransientModels = nil
		events = append(events, cooldownEvent{
			scope: "model", provider: provider, model: model, reason: reason, cooldown: d,
		})
	case failureServerError:
		m.consecutiveTransient++
		d := transientCooldownBase
		if m.consecutiveTransient >= 2 {
			d = transientCooldownEscalated
		}
		until := now.Add(d)
		if until.After(m.cooldownUntil) {
			m.cooldownUntil = until
		}
		m.reason = reason
		p.consecutiveTransientModels = nil
		events = append(events, cooldownEvent{
			scope: "model", provider: provider, model: model, reason: reason, cooldown: d, consecutive: m.consecutiveTransient,
		})
	case failureTransientGateway:
		m.consecutiveTransient++
		d := transientCooldownBase
		if m.consecutiveTransient >= 2 {
			d = transientCooldownEscalated
		}
		until := now.Add(d)
		if until.After(m.cooldownUntil) {
			m.cooldownUntil = until
		}
		m.reason = reason
		events = append(events, cooldownEvent{
			scope: "model", provider: provider, model: model, reason: reason, cooldown: d, consecutive: m.consecutiveTransient,
		})
		if !slices.Contains(p.consecutiveTransientModels, canon) {
			p.consecutiveTransientModels = append(p.consecutiveTransientModels, canon)
		}
		if len(p.consecutiveTransientModels) >= 2 {
			pUntil := now.Add(providerTransientCooldown)
			if pUntil.After(p.cooldownUntil) {
				p.cooldownUntil = pUntil
			}
			p.reason = "provider_cascade_transient"
			p.consecutiveTransientModels = nil
			events = append(events, cooldownEvent{
				scope: "provider", provider: provider, reason: "provider_cascade_transient", cooldown: providerTransientCooldown,
			})
		}
	}
	return events
}

func parseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return rateLimitDefaultCooldown
	}
	var d time.Duration
	if secs, err := strconv.Atoi(header); err == nil {
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(header); err == nil {
		d = t.Sub(now)
	} else {
		return rateLimitDefaultCooldown
	}
	if d <= 0 {
		return rateLimitDefaultCooldown
	}
	if d < minRetryAfter {
		return minRetryAfter
	}
	if d > maxRetryAfter {
		return maxRetryAfter
	}
	return d
}

func isNetworkTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func classifyFailure(parentCtx context.Context, err error, meta *responseMeta) (failureKind, string, string) {
	if err == nil {
		return failureNone, "", ""
	}
	if parentCtx != nil && parentCtx.Err() != nil {
		// Do not penalize models or providers when the caller cancelled or the
		// outer batch/stage budget expired before this attempt completed.
		return failureNone, "", ""
	}
	if errors.Is(err, context.Canceled) {
		return failureNone, "", ""
	}

	status, retryAfter := meta.snapshot()
	var httpErr *providerHTTPError
	if errors.As(err, &httpErr) {
		if httpErr.status > 0 {
			status = httpErr.status
		}
		if httpErr.retryAfter != "" {
			retryAfter = httpErr.retryAfter
		}
	}
	var apiErr genai.APIError
	if errors.As(err, &apiErr) && status == 0 {
		status = apiErr.Code
	}
	var apiErrPtr *genai.APIError
	if errors.As(err, &apiErrPtr) && apiErrPtr != nil && status == 0 {
		status = apiErrPtr.Code
	}

	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return failureAuth, "auth_failed", ""
	case http.StatusNotFound:
		return failureModelUnavailable, "model_unavailable", ""
	case http.StatusTooManyRequests:
		return failureRateLimit, "rate_limited", retryAfter
	case http.StatusInternalServerError:
		return failureServerError, "server_error", ""
	case http.StatusServiceUnavailable:
		return failureTransientGateway, "service_unavailable", ""
	case http.StatusGatewayTimeout:
		return failureTransientGateway, "gateway_timeout", ""
	}

	if errors.Is(err, context.DeadlineExceeded) || isNetworkTimeoutError(err) {
		return failureTransientGateway, "provider_timeout", ""
	}
	if isModelUnavailableError(err) {
		return failureModelUnavailable, "model_unavailable", ""
	}
	return failureNone, "", ""
}

func (c *Client) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Client) providerAPIKey(provider string) string {
	if c == nil || c.cfg == nil {
		return ""
	}
	switch provider {
	case "gemini":
		return c.cfg.GeminiAPIKey
	case "groq":
		return c.cfg.GroqAPIKey
	case "mistral":
		return c.cfg.MistralAPIKey
	default:
		return ""
	}
}

func (c *Client) recordAttemptOutcome(parentCtx context.Context, provider, model string, err error, meta *responseMeta) {
	if err == nil {
		c.breaker.recordSuccess(provider, model)
		return
	}
	kind, reason, retryAfter := classifyFailure(parentCtx, err, meta)
	if kind == failureNone {
		return
	}
	events := c.breaker.recordFailure(provider, model, kind, reason, retryAfter, c.currentTime())
	logger := utils.LoggerWithTrace(parentCtx)
	for _, ev := range events {
		attrs := []any{
			"scope", ev.scope,
			"provider", ev.provider,
			"reason_code", ev.reason,
			"session_disabled", ev.sessionDisabled,
		}
		if ev.model != "" {
			attrs = append(attrs, "model", ev.model)
		}
		if ev.cooldown > 0 {
			attrs = append(attrs, "cooldown_s", int64(ev.cooldown.Seconds()))
		}
		if ev.consecutive > 0 {
			attrs = append(attrs, "consecutive_failures", ev.consecutive)
		}
		logger.Warn("ai_cooldown_applied", attrs...)
	}
}

func logCooldownSkipped(ctx context.Context, provider, model string, decision candidateDecision, now time.Time) {
	attrs := []any{
		"scope", decision.scope,
		"provider", provider,
		"model", model,
		"reason_code", decision.reason,
		"session_disabled", decision.permanentlyDisabled,
	}
	if !decision.permanentlyDisabled && decision.cooldownUntil.After(now) {
		attrs = append(attrs, "remaining_ms", decision.cooldownUntil.Sub(now).Milliseconds())
	}
	utils.LoggerWithTrace(ctx).Info("ai_cooldown_skipped", attrs...)
}

func logCooldownProbe(ctx context.Context, provider, model string, expiry, now time.Time) {
	remainingMs := max(int64(0), expiry.Sub(now).Milliseconds())
	utils.LoggerWithTrace(ctx).Info("ai_cooldown_probe",
		"provider", provider,
		"model", model,
		"reason_code", "half_open_probe",
		"cooldown_remaining_ms", remainingMs,
	)
}

// SyncCatalogAvailability refreshes disabled models for a provider against a newly
// fetched catalog, re-enabling recovered models and disabling configured models
// missing from the non-empty catalog.
func (c *Client) SyncCatalogAvailability(provider string, configured, available []string) {
	if c == nil {
		return
	}
	c.breaker.clearDisabledModels(provider)
	if provider == "gemini" {
		c.unavailableModels.Range(func(key, _ any) bool {
			c.unavailableModels.Delete(key)
			return true
		})
	}
	if len(available) == 0 {
		return
	}
	allowed := make(map[string]bool, len(available))
	for _, m := range available {
		allowed[canonicalModelName(provider, m)] = true
	}
	for _, m := range configured {
		if !allowed[canonicalModelName(provider, m)] {
			c.breaker.disableModel(provider, m, "catalog_unavailable")
			if provider == "gemini" {
				c.unavailableModels.Store(m, true)
			}
		}
	}
}
