package auth

import (
	"context"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Protocol families treat OpenAI chat-completions and Responses as one family so
// an OpenAI-style request prefers any OpenAI-line upstream (codex, xai, generic
// OpenAI-compatible) even when a light protocol normalization is still required.
var (
	nativeProtocolClaudeFamily = map[sdktranslator.Format]bool{
		sdktranslator.FormatClaude: true,
	}
	nativeProtocolOpenAIFamily = map[sdktranslator.Format]bool{
		sdktranslator.FormatOpenAI:         true,
		sdktranslator.FormatOpenAIResponse: true,
		sdktranslator.FormatCodex:          true,
	}
	nativeProtocolGeminiFamily = map[sdktranslator.Format]bool{
		sdktranslator.FormatGemini:      true,
		sdktranslator.FormatAntigravity: true,
	}
	nativeProtocolInteractionsFamily = map[sdktranslator.Format]bool{
		sdktranslator.FormatInteractions: true,
	}
)

// nativeProtocolFamilyFormats maps a request entry protocol to the upstream
// formats considered same-family. A nil result means no preference applies.
func nativeProtocolFamilyFormats(source sdktranslator.Format) map[sdktranslator.Format]bool {
	switch source {
	case sdktranslator.FormatClaude:
		return nativeProtocolClaudeFamily
	case sdktranslator.FormatOpenAI, sdktranslator.FormatOpenAIResponse:
		return nativeProtocolOpenAIFamily
	case sdktranslator.FormatGemini:
		return nativeProtocolGeminiFamily
	case sdktranslator.FormatInteractions:
		return nativeProtocolInteractionsFamily
	default:
		return nil
	}
}

// nativeProtocolUpstreamFormat classifies a candidate credential's upstream
// protocol for family matching. It resolves the cases requestToFormat cannot
// see at selection time: Copilot plans its actual route only after selection,
// so its Claude models are matched by name; Vertex credentials with the
// per-credential interactions flag speak the native Interactions API.
func nativeProtocolUpstreamFormat(auth *Auth, providerKey string, executor ProviderExecutor, model string, opts cliproxyexecutor.Options) sdktranslator.Format {
	switch providerKey {
	case "copilot":
		name := strings.ToLower(strings.TrimSpace(thinking.ParseSuffix(model).ModelName))
		if strings.HasPrefix(name, "claude") {
			return sdktranslator.FormatClaude
		}
	case "vertex":
		if vertexNativeInteractionsAuth(auth) {
			return sdktranslator.FormatInteractions
		}
	}
	return requestToFormat(providerKey, executor, cliproxyexecutor.Request{Model: model}, opts)
}

// vertexNativeInteractionsAuth mirrors the Vertex executor's per-credential
// opt-in to native Interactions routing.
func vertexNativeInteractionsAuth(auth *Auth) bool {
	if auth == nil {
		return false
	}
	if v := strings.TrimSpace(auth.Attributes["interactions"]); strings.EqualFold(v, "true") || strings.EqualFold(v, "1") {
		return true
	}
	if v, ok := auth.Metadata["interactions"].(bool); ok && v {
		return true
	}
	return false
}

// nativeProtocolRouteModelKey carries the route model to the preference layer
// on the legacy path, where built-in chains receive an empty model argument.
// It only feeds family classification; base selector keys stay unchanged.
type nativeProtocolRouteModelKey struct{}

func withNativeProtocolRouteModel(ctx context.Context, model string) context.Context {
	if strings.TrimSpace(model) == "" {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, nativeProtocolRouteModelKey{}, model)
}

func nativeProtocolRouteModel(ctx context.Context, model string) string {
	if strings.TrimSpace(model) != "" || ctx == nil {
		return model
	}
	if v, ok := ctx.Value(nativeProtocolRouteModelKey{}).(string); ok {
		return v
	}
	return model
}

// NativeProtocolPreferenceSelector prefers credentials whose upstream protocol
// family matches the request entry protocol when several providers serve the
// same model at the same priority. It wraps the base rotation strategy and sits
// below SessionAffinitySelector so established session bindings and explicit
// pins are never displaced; the preference only steers fresh selections.
//
// The candidate list handed to Pick is already narrowed to the highest
// available priority tier (by the manager, or by affinity for its fallback), so
// filtering here never crosses priority tiers. When no same-family credential
// is usable the full list is retried, keeping failover behavior intact.
//
// This selector serves the legacy selection path (session affinity, plugin
// scheduler fallbacks); manager-built chains with a built-in base strategy get
// the same preference inside the scheduler fast path instead.
type NativeProtocolPreferenceSelector struct {
	fallback Selector

	mu             sync.RWMutex
	executorLookup func(string) (ProviderExecutor, bool)
}

// NewNativeProtocolPreferenceSelector wraps fallback with same-family preference.
// Only Pick, ForgetAuth/ForgetAuthUpTo and Stop are forwarded; wrapping a custom
// selector hides its other optional interfaces (OnResult, Invalidate*, ...)
// from the manager, so wrap built-in strategies unless those are not needed.
func NewNativeProtocolPreferenceSelector(fallback Selector) *NativeProtocolPreferenceSelector {
	return &NativeProtocolPreferenceSelector{fallback: fallback}
}

// SetExecutorLookup injects the manager's executor resolver so per-executor
// RequestToFormat overrides (for example Kimi switching between Claude and
// OpenAI modes) participate in the family match. Without it the provider
// default mapping in requestToFormat is used. NewManager and Manager.SetSelector
// wire this automatically for manager-built chains.
func (s *NativeProtocolPreferenceSelector) SetExecutorLookup(lookup func(string) (ProviderExecutor, bool)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.executorLookup = lookup
	s.mu.Unlock()
}

func (s *NativeProtocolPreferenceSelector) executorFor(provider string) ProviderExecutor {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	lookup := s.executorLookup
	s.mu.RUnlock()
	if lookup == nil {
		return nil
	}
	executor, _ := lookup(provider)
	return executor
}

// ForgetAuth passes through so affinity can clear base rotation state.
func (s *NativeProtocolPreferenceSelector) ForgetAuth(authID string) {
	if s == nil {
		return
	}
	if forgetter, ok := s.fallback.(interface{ ForgetAuth(string) }); ok && forgetter != nil {
		forgetter.ForgetAuth(authID)
	}
}

// ForgetAuthUpTo passes through so affinity can clear epoch-scoped base state.
// Fallbacks that only implement ForgetAuth still get their state cleared.
func (s *NativeProtocolPreferenceSelector) ForgetAuthUpTo(authID string, maxEpoch, maxGen uint64) {
	if s == nil {
		return
	}
	if forgetter, ok := s.fallback.(interface {
		ForgetAuthUpTo(string, uint64, uint64)
	}); ok && forgetter != nil {
		forgetter.ForgetAuthUpTo(authID, maxEpoch, maxGen)
		return
	}
	s.ForgetAuth(authID)
}

// Stop forwards to a stoppable fallback so replacing the selector chain still
// releases the wrapped selector's resources.
func (s *NativeProtocolPreferenceSelector) Stop() {
	if s == nil {
		return
	}
	if stoppable, ok := s.fallback.(StoppableSelector); ok && stoppable != nil {
		stoppable.Stop()
	}
}

// Pick delegates to the fallback strategy, restricting candidates to the
// same-protocol family when that subset is non-empty and no pin is active.
func (s *NativeProtocolPreferenceSelector) Pick(ctx context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	if s == nil || s.fallback == nil {
		return nil, &Error{Code: "auth_not_found", Message: "no selector configured"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	preferred, filtered := s.preferredAuths(nativeProtocolRouteModel(ctx, model), opts, auths)
	if !filtered {
		return s.fallback.Pick(ctx, provider, model, opts, auths)
	}
	// Namespace the base rotation so picks from one family never reset another
	// family's cursor on the shared provider:model ring.
	subCtx := context.WithValue(ctx, selectorRotationNamespaceKey{}, string(opts.SourceFormat))
	selected, errPick := s.fallback.Pick(subCtx, provider, model, opts, preferred)
	if errPick != nil && (isAuthNotFoundError(errPick) || isAuthUnavailableError(errPick)) {
		return s.fallback.Pick(ctx, provider, model, opts, auths)
	}
	return selected, errPick
}

// preferredAuths returns the same-family subset when the preference applies and
// narrows the pool; otherwise it returns auths unchanged. Pins, single
// candidates and unmapped entry protocols always keep the full pool.
func (s *NativeProtocolPreferenceSelector) preferredAuths(model string, opts cliproxyexecutor.Options, auths []*Auth) ([]*Auth, bool) {
	if len(auths) < 2 || pinnedAuthIDFromMetadata(opts.Metadata) != "" {
		return auths, false
	}
	acceptable := nativeProtocolFamilyFormats(opts.SourceFormat)
	if len(acceptable) == 0 {
		return auths, false
	}
	preferred := s.filterByFamily(auths, acceptable, model, opts)
	if len(preferred) == 0 || len(preferred) == len(auths) {
		return auths, false
	}
	return preferred, true
}

func (s *NativeProtocolPreferenceSelector) filterByFamily(auths []*Auth, acceptable map[sdktranslator.Format]bool, model string, opts cliproxyexecutor.Options) []*Auth {
	out := make([]*Auth, 0, len(auths))
	executors := make(map[string]ProviderExecutor)
	for _, auth := range auths {
		if auth == nil {
			continue
		}
		providerKey := canonicalSchedulingProvider(executorKeyFromAuth(auth))
		executor, cached := executors[providerKey]
		if !cached {
			executor = s.executorFor(providerKey)
			executors[providerKey] = executor
		}
		if acceptable[nativeProtocolUpstreamFormat(auth, providerKey, executor, model, opts)] {
			out = append(out, auth)
		}
	}
	return out
}

// unwrapNativeProtocolPreference removes a preference layer so concrete base
// selector type assertions keep seeing the underlying strategy.
func unwrapNativeProtocolPreference(selector Selector) Selector {
	if pref, ok := selector.(*NativeProtocolPreferenceSelector); ok && pref != nil {
		return pref.fallback
	}
	return selector
}

// selectorHasNativeProtocolPreference reports whether the chain contains the
// preference layer, looking through a top-level affinity wrapper.
func selectorHasNativeProtocolPreference(selector Selector) bool {
	if affinity, ok := selector.(*SessionAffinitySelector); ok && affinity != nil {
		selector = affinity.fallback
	}
	_, ok := selector.(*NativeProtocolPreferenceSelector)
	return ok
}

// SetNativeProtocolExecutorLookup wires the manager executor resolver into the
// preference layer wherever it sits in the selector chain.
func SetNativeProtocolExecutorLookup(selector Selector, lookup func(string) (ProviderExecutor, bool)) {
	if affinity, ok := selector.(*SessionAffinitySelector); ok && affinity != nil {
		selector = affinity.fallback
	}
	if pref, ok := selector.(*NativeProtocolPreferenceSelector); ok && pref != nil {
		pref.SetExecutorLookup(lookup)
	}
}
