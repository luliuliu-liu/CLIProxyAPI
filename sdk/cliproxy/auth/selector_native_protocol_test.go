package auth

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const nativeProtocolTestModel = "native-protocol-test-model"

func nativeProtocolAuth(id, provider, priority string) *Auth {
	attrs := map[string]string{"api_key": "key-" + id}
	if priority != "" {
		attrs["priority"] = priority
	}
	return &Auth{
		ID:         id,
		Provider:   provider,
		Status:     StatusActive,
		Metadata:   map[string]any{"disable_cooling": true},
		Attributes: attrs,
	}
}

func nativeProtocolOpts(source sdktranslator.Format) cliproxyexecutor.Options {
	return cliproxyexecutor.Options{SourceFormat: source}
}

// nativeProtocolOverrideExecutor reports a fixed upstream format regardless of
// the provider default, exercising the executor RequestToFormat override path.
type nativeProtocolOverrideExecutor struct {
	provider string
	format   sdktranslator.Format
}

func (e *nativeProtocolOverrideExecutor) Identifier() string { return e.provider }
func (e *nativeProtocolOverrideExecutor) RequestToFormat(cliproxyexecutor.Request, cliproxyexecutor.Options) sdktranslator.Format {
	return e.format
}
func (e *nativeProtocolOverrideExecutor) Execute(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, nil
}
func (e *nativeProtocolOverrideExecutor) ExecuteStream(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return nil, nil
}
func (e *nativeProtocolOverrideExecutor) Refresh(context.Context, *Auth) (*Auth, error) {
	return nil, nil
}
func (e *nativeProtocolOverrideExecutor) CountTokens(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, nil
}
func (e *nativeProtocolOverrideExecutor) HttpRequest(context.Context, *Auth, *http.Request) (*http.Response, error) {
	return nil, nil
}

func TestNativeProtocolFamilyFormats(t *testing.T) {
	cases := []struct {
		source sdktranslator.Format
		want   []sdktranslator.Format
	}{
		{sdktranslator.FormatClaude, []sdktranslator.Format{sdktranslator.FormatClaude}},
		{sdktranslator.FormatOpenAI, []sdktranslator.Format{sdktranslator.FormatOpenAI, sdktranslator.FormatOpenAIResponse, sdktranslator.FormatCodex}},
		{sdktranslator.FormatOpenAIResponse, []sdktranslator.Format{sdktranslator.FormatOpenAI, sdktranslator.FormatOpenAIResponse, sdktranslator.FormatCodex}},
		{sdktranslator.FormatGemini, []sdktranslator.Format{sdktranslator.FormatGemini, sdktranslator.FormatAntigravity}},
		{sdktranslator.FormatInteractions, []sdktranslator.Format{sdktranslator.FormatInteractions}},
	}
	for _, tc := range cases {
		got := nativeProtocolFamilyFormats(tc.source)
		if len(got) != len(tc.want) {
			t.Fatalf("source %s: got %v, want %v", tc.source, got, tc.want)
		}
		for _, format := range tc.want {
			if !got[format] {
				t.Fatalf("source %s: missing %s in %v", tc.source, format, got)
			}
		}
	}
	if got := nativeProtocolFamilyFormats(sdktranslator.Format("openai-image")); got != nil {
		t.Fatalf("openai-image should have no preference, got %v", got)
	}
}

func TestNativeProtocolPreferenceSelectorPick(t *testing.T) {
	codex := nativeProtocolAuth("codex-1", "codex", "")
	claude := nativeProtocolAuth("claude-1", "claude", "")
	openai := nativeProtocolAuth("openai-1", "openai", "")
	gemini := nativeProtocolAuth("gemini-1", "gemini", "")

	cases := []struct {
		name   string
		source sdktranslator.Format
		auths  []*Auth
		wantID string
		// seedCursor pre-advances the base rotation so a bare selector would
		// pick a different credential and the assertion cannot pass vacuously.
		seedCursor string
	}{
		{"claude prefers claude over codex", sdktranslator.FormatClaude, []*Auth{codex, claude}, "claude-1", "claude-1"},
		{"responses prefers codex over claude", sdktranslator.FormatOpenAIResponse, []*Auth{claude, codex}, "codex-1", ""},
		{"chat prefers codex family over claude", sdktranslator.FormatOpenAI, []*Auth{claude, codex}, "codex-1", ""},
		{"chat prefers openai over claude", sdktranslator.FormatOpenAI, []*Auth{claude, openai}, "openai-1", ""},
		{"gemini prefers gemini over claude", sdktranslator.FormatGemini, []*Auth{claude, gemini}, "gemini-1", ""},
		{"single candidate delegates", sdktranslator.FormatOpenAIResponse, []*Auth{claude}, "claude-1", ""},
		{"all same family delegates full pool", sdktranslator.FormatClaude, []*Auth{claude, nativeProtocolAuth("claude-2", "claude", "")}, "claude-1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := &RoundRobinSelector{}
			if tc.seedCursor != "" {
				base.lastPicked = map[string]string{"mixed:" + canonicalModelLookupKey(nativeProtocolTestModel): tc.seedCursor}
			}
			selector := NewNativeProtocolPreferenceSelector(base)
			got, err := selector.Pick(context.Background(), "mixed", nativeProtocolTestModel, nativeProtocolOpts(tc.source), tc.auths)
			if err != nil {
				t.Fatalf("Pick: %v", err)
			}
			if got.ID != tc.wantID {
				t.Fatalf("picked %s, want %s", got.ID, tc.wantID)
			}
		})
	}
}

func TestNativeProtocolPreferenceFallsBackWhenFamilyUnavailable(t *testing.T) {
	codex := nativeProtocolAuth("codex-1", "codex", "")
	claude := nativeProtocolAuth("claude-1", "claude", "")
	claude.Disabled = true

	selector := NewNativeProtocolPreferenceSelector(&RoundRobinSelector{})
	got, err := selector.Pick(context.Background(), "mixed", nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatClaude), []*Auth{codex, claude})
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if got.ID != "codex-1" {
		t.Fatalf("expected fallback to codex-1, got %s", got.ID)
	}
}

// A pin is enforced by the manager upstream of the selector; the wrapper must
// simply not family-filter when a pin is present. With a Responses source the
// family choice would be codex, so matching the bare selector proves bypass.
func TestNativeProtocolPreferenceRespectsPin(t *testing.T) {
	auths := []*Auth{
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("claude-1", "claude", ""),
	}
	opts := nativeProtocolOpts(sdktranslator.FormatOpenAIResponse)
	opts.Metadata = map[string]any{cliproxyexecutor.PinnedAuthMetadataKey: "claude-1"}

	wrapped := NewNativeProtocolPreferenceSelector(&RoundRobinSelector{})
	got, err := wrapped.Pick(context.Background(), "mixed", nativeProtocolTestModel, opts, auths)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	bare, errBare := (&RoundRobinSelector{}).Pick(context.Background(), "mixed", nativeProtocolTestModel, opts, auths)
	if errBare != nil {
		t.Fatalf("bare Pick: %v", errBare)
	}
	if got.ID != bare.ID {
		t.Fatalf("pin should bypass family filtering: wrapped %s, bare %s", got.ID, bare.ID)
	}
}

// An entry protocol with no family mapping must delegate untouched.
func TestNativeProtocolPreferenceNoFamilyDelegates(t *testing.T) {
	auths := []*Auth{
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("claude-1", "claude", ""),
	}
	opts := nativeProtocolOpts(sdktranslator.Format("openai-image"))
	wrapped := NewNativeProtocolPreferenceSelector(&RoundRobinSelector{})
	got, err := wrapped.Pick(context.Background(), "mixed", nativeProtocolTestModel, opts, auths)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	bare, errBare := (&RoundRobinSelector{}).Pick(context.Background(), "mixed", nativeProtocolTestModel, opts, auths)
	if errBare != nil {
		t.Fatalf("bare Pick: %v", errBare)
	}
	if got.ID != bare.ID {
		t.Fatalf("no-family source should delegate: wrapped %s, bare %s", got.ID, bare.ID)
	}
}

func TestNativeProtocolPreferenceExecutorOverride(t *testing.T) {
	codex := nativeProtocolAuth("codex-1", "codex", "")
	kimi := nativeProtocolAuth("kimi-1", "kimi", "")
	selector := NewNativeProtocolPreferenceSelector(&RoundRobinSelector{})
	selector.SetExecutorLookup(func(provider string) (ProviderExecutor, bool) {
		if provider == "kimi" {
			return &nativeProtocolOverrideExecutor{provider: "kimi", format: sdktranslator.FormatClaude}, true
		}
		return nil, false
	})

	got, err := selector.Pick(context.Background(), "mixed", nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatClaude), []*Auth{codex, kimi})
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if got.ID != "kimi-1" {
		t.Fatalf("kimi in Claude mode should be preferred, got %s", got.ID)
	}
}

func TestNativeProtocolPreferenceWeighted(t *testing.T) {
	// codex carries the larger weight so a bare weighted selector would pick
	// codex-1; only the family preference can make claude-1 win.
	codex := nativeProtocolAuth("codex-1", "codex", "")
	codex.Attributes[AttributeWeight] = "10"
	claude := nativeProtocolAuth("claude-1", "claude", "")
	claude.Attributes[AttributeWeight] = "1"

	selector := NewNativeProtocolPreferenceSelector(&WeightedRoundRobinSelector{})
	got, err := selector.Pick(context.Background(), "mixed", nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatClaude), []*Auth{codex, claude})
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if got.ID != "claude-1" {
		t.Fatalf("weighted should prefer claude family, got %s", got.ID)
	}
}

func newNativeProtocolManager(t *testing.T, selector Selector, auths ...*Auth) *Manager {
	t.Helper()
	return newNativeProtocolManagerForModel(t, selector, nativeProtocolTestModel, auths...)
}

func newNativeProtocolManagerForModel(t *testing.T, selector Selector, model string, auths ...*Auth) *Manager {
	t.Helper()
	if selector == nil {
		selector = NewNativeProtocolPreferenceSelector(&RoundRobinSelector{})
	}
	manager := NewManager(nil, selector, nil)
	manager.SetRetryConfig(0, time.Second, 0)
	providers := map[string]bool{}
	for _, auth := range auths {
		if !providers[auth.Provider] {
			manager.RegisterExecutor(&successExecutor{provider: auth.Provider})
			providers[auth.Provider] = true
		}
		registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: model, SourceModelID: model}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
		if _, err := manager.Register(WithSkipPersist(context.Background()), auth); err != nil {
			t.Fatalf("register %s: %v", auth.ID, err)
		}
	}
	return manager
}

func TestNativeProtocolManagerSamePriorityFamily(t *testing.T) {
	cases := []struct {
		source sdktranslator.Format
		want   string
	}{
		{sdktranslator.FormatClaude, "claude"},
		{sdktranslator.FormatOpenAIResponse, "codex"},
		{sdktranslator.FormatOpenAI, "codex"},
	}
	for _, tc := range cases {
		t.Run(string(tc.source), func(t *testing.T) {
			manager := newNativeProtocolManager(t, nil,
				nativeProtocolAuth("codex-1", "codex", ""),
				nativeProtocolAuth("claude-1", "claude", ""))
			auth, _, provider, err := manager.pickNextMixed(context.Background(), []string{"codex", "claude"}, nativeProtocolTestModel, nativeProtocolOpts(tc.source), map[string]struct{}{})
			if err != nil {
				t.Fatalf("pickNextMixed: %v", err)
			}
			if provider != tc.want {
				t.Fatalf("source %s picked provider %s (auth %s), want %s", tc.source, provider, auth.ID, tc.want)
			}
		})
	}
}

func TestNativeProtocolManagerPriorityWinsOverFamily(t *testing.T) {
	manager := newNativeProtocolManager(t, nil,
		nativeProtocolAuth("codex-1", "codex", "1"),
		nativeProtocolAuth("claude-1", "claude", "0"))
	_, _, provider, err := manager.pickNextMixed(context.Background(), []string{"codex", "claude"}, nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatClaude), map[string]struct{}{})
	if err != nil {
		t.Fatalf("pickNextMixed: %v", err)
	}
	if provider != "codex" {
		t.Fatalf("higher priority codex should win over same-family claude, got %s", provider)
	}
}

func TestNativeProtocolManagerAffinityBindingPreserved(t *testing.T) {
	affinity := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: NewNativeProtocolPreferenceSelector(&RoundRobinSelector{}),
		TTL:      time.Hour,
	})
	defer affinity.Stop()
	manager := newNativeProtocolManager(t, affinity,
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("claude-1", "claude", ""))

	session := http.Header{"X-Session-Id": []string{"native-protocol-sess"}}
	first := nativeProtocolOpts(sdktranslator.FormatOpenAIResponse)
	first.Headers = session
	_, _, provider, err := manager.pickNextMixed(context.Background(), []string{"codex", "claude"}, nativeProtocolTestModel, first, map[string]struct{}{})
	if err != nil {
		t.Fatalf("first pick: %v", err)
	}
	if provider != "codex" {
		t.Fatalf("first pick should bind codex, got %s", provider)
	}

	second := nativeProtocolOpts(sdktranslator.FormatClaude)
	second.Headers = session
	_, _, provider, err = manager.pickNextMixed(context.Background(), []string{"codex", "claude"}, nativeProtocolTestModel, second, map[string]struct{}{})
	if err != nil {
		t.Fatalf("second pick: %v", err)
	}
	if provider != "codex" {
		t.Fatalf("established binding must survive family preference, got %s", provider)
	}
}

// Alternating entry protocols must not collapse round-robin onto the first
// credential of each family: every credential keeps its share.
func TestNativeProtocolManagerRoundRobinAlternation(t *testing.T) {
	manager := newNativeProtocolManager(t, nil,
		nativeProtocolAuth("claude-1", "claude", ""),
		nativeProtocolAuth("claude-2", "claude", ""),
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("codex-2", "codex", ""))
	counts := map[string]int{}
	for i := 0; i < 20; i++ {
		source := sdktranslator.FormatClaude
		if i%2 == 1 {
			source = sdktranslator.FormatOpenAIResponse
		}
		auth, _, _, err := manager.pickNextMixed(context.Background(), []string{"codex", "claude"}, nativeProtocolTestModel, nativeProtocolOpts(source), map[string]struct{}{})
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		counts[auth.ID]++
	}
	for _, id := range []string{"claude-1", "claude-2", "codex-1", "codex-2"} {
		if counts[id] != 5 {
			t.Fatalf("credential %s picked %d times, want 5 (distribution %v)", id, counts[id], counts)
		}
	}
}

// Models sharing credentials rotate independently even though the legacy
// built-in selector ring is keyed without the model name.
func TestNativeProtocolManagerCrossModelRotation(t *testing.T) {
	const model1, model2 = "native-protocol-m1", "native-protocol-m2"
	manager := NewManager(nil, NewNativeProtocolPreferenceSelector(&RoundRobinSelector{}), nil)
	manager.SetRetryConfig(0, time.Second, 0)
	manager.RegisterExecutor(&successExecutor{provider: "claude"})
	specs := []struct {
		id     string
		models []string
	}{
		{"a", []string{model1, model2}},
		{"b", []string{model1, model2}},
		{"c", []string{model2}},
	}
	for _, spec := range specs {
		infos := make([]*registry.ModelInfo, 0, len(spec.models))
		for _, model := range spec.models {
			infos = append(infos, &registry.ModelInfo{ID: model})
		}
		registry.GetGlobalRegistry().RegisterClient(spec.id, "claude", infos)
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(spec.id) })
		if _, err := manager.Register(WithSkipPersist(context.Background()), nativeProtocolAuth(spec.id, "claude", "")); err != nil {
			t.Fatalf("register %s: %v", spec.id, err)
		}
	}
	counts := map[string]map[string]int{model1: {}, model2: {}}
	for i := 0; i < 12; i++ {
		model := model1
		if i%2 == 1 {
			model = model2
		}
		auth, _, _, err := manager.pickNextMixed(context.Background(), []string{"claude"}, model, nativeProtocolOpts(sdktranslator.FormatClaude), map[string]struct{}{})
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		counts[model][auth.ID]++
	}
	if counts[model1]["a"] != 3 || counts[model1]["b"] != 3 {
		t.Fatalf("model1 distribution %v, want a=3 b=3", counts[model1])
	}
	if counts[model2]["a"] != 2 || counts[model2]["b"] != 2 || counts[model2]["c"] != 2 {
		t.Fatalf("model2 distribution %v, want a=2 b=2 c=2", counts[model2])
	}
}

// Downstream WebSocket requests keep preferring websocket-enabled credentials
// for single-provider codex/xai models, as the scheduler fast path did before.
func TestNativeProtocolManagerWebsocketPreference(t *testing.T) {
	for _, strategy := range []string{"round-robin", "fill-first"} {
		t.Run(strategy, func(t *testing.T) {
			var base Selector = &RoundRobinSelector{}
			if strategy == "fill-first" {
				base = &FillFirstSelector{}
			}
			wsA := nativeProtocolAuth("codex-ws-a", "codex", "")
			wsA.Attributes["websockets"] = "true"
			wsB := nativeProtocolAuth("codex-ws-b", "codex", "")
			wsB.Attributes["websockets"] = "true"
			manager := newNativeProtocolManager(t, NewNativeProtocolPreferenceSelector(base),
				nativeProtocolAuth("codex-http", "codex", ""), wsA, wsB)
			ctx := cliproxyexecutor.WithDownstreamWebsocket(context.Background())
			for i := 0; i < 6; i++ {
				auth, _, _, err := manager.pickNextMixed(ctx, []string{"codex"}, nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatOpenAIResponse), map[string]struct{}{})
				if err != nil {
					t.Fatalf("pick %d: %v", i, err)
				}
				if auth.ID == "codex-http" {
					t.Fatalf("pick %d landed on the HTTP-only credential", i)
				}
			}
		})
	}
}

// Weighted routing keeps the cross-priority websocket preference.
func TestNativeProtocolManagerWeightedWebsocketAcrossPriorities(t *testing.T) {
	httpAuth := nativeProtocolAuth("codex-http", "codex", "10")
	wsA := nativeProtocolAuth("codex-ws-a", "codex", "0")
	wsA.Attributes["websockets"] = "true"
	wsB := nativeProtocolAuth("codex-ws-b", "codex", "0")
	wsB.Attributes["websockets"] = "true"
	manager := newNativeProtocolManager(t, NewNativeProtocolPreferenceSelector(&WeightedRoundRobinSelector{}), httpAuth, wsA, wsB)
	ctx := cliproxyexecutor.WithDownstreamWebsocket(context.Background())
	for i := 0; i < 6; i++ {
		auth, _, _, err := manager.pickNextMixed(ctx, []string{"codex"}, nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatOpenAIResponse), map[string]struct{}{})
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		if auth.ID == "codex-http" {
			t.Fatalf("pick %d landed on the HTTP-only credential", i)
		}
	}
}

// Fill-first keeps the request's provider order for entry protocols without a
// family mapping instead of falling back to global credential ID order.
func TestNativeProtocolManagerFillFirstProviderOrder(t *testing.T) {
	manager := newNativeProtocolManager(t, NewNativeProtocolPreferenceSelector(&FillFirstSelector{}),
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("claude-1", "claude", ""))
	auth, _, _, err := manager.pickNextMixed(context.Background(), []string{"codex", "claude"}, nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.Format("")), map[string]struct{}{})
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if auth.ID != "codex-1" {
		t.Fatalf("fill-first without a family mapping picked %s, want codex-1 (provider order)", auth.ID)
	}
}

// The production affinity chain charges sticky traffic against weighted peers
// exactly like the bare affinity(weighted) chain.
func TestNativeProtocolAffinityWeightedStickyCredits(t *testing.T) {
	weighted := &WeightedRoundRobinSelector{}
	selector := NewSessionAffinitySelector(NewNativeProtocolPreferenceSelector(weighted))
	t.Cleanup(selector.Stop)
	auths := []*Auth{
		{ID: "a", Provider: "codex", Attributes: map[string]string{AttributeWeight: "3"}},
		{ID: "b", Provider: "codex"},
	}
	opts := cliproxyexecutor.Options{Headers: http.Header{"Session_id": {"busy"}}}
	sessionID := CanonicalSessionID(opts.Headers, nil, nil)
	key := "codex::" + sessionID + "::model"
	selector.cache.setSessionAliases("b", "codex", sessionID, key)
	for i := 0; i < 4; i++ {
		picked, errPick := selector.Pick(context.Background(), "codex", "model", opts, auths)
		if errPick != nil || picked == nil || picked.ID != "b" {
			t.Fatalf("sticky request %d: pick=%v err=%v", i, picked, errPick)
		}
	}
	state := weightedStateForTest(t, weighted, "codex:model", "a", "b")
	if state.currentForTest()["a"] != 12 || state.currentForTest()["b"] != -12 {
		t.Fatalf("sticky credits: current=%v, want a=12 b=-12", state.currentForTest())
	}
	for i := 0; i < 12; i++ {
		picked, errPick := selector.Pick(context.Background(), "codex", "model", cliproxyexecutor.Options{}, auths)
		if errPick != nil || picked == nil || picked.ID != "a" {
			t.Fatalf("compensation %d: pick=%v err=%v", i, picked, errPick)
		}
	}
	if state.currentForTest()["a"] != 0 || state.currentForTest()["b"] != 0 {
		t.Fatalf("compensated credits: current=%v, want zeros", state.currentForTest())
	}
}

// Cold weighted selections under affinity still prefer the request's family
// even when the other family carries more weight.
func TestNativeProtocolAffinityWeightedFamilyPreference(t *testing.T) {
	weighted := &WeightedRoundRobinSelector{}
	selector := NewSessionAffinitySelector(NewNativeProtocolPreferenceSelector(weighted))
	t.Cleanup(selector.Stop)
	codex := nativeProtocolAuth("codex-1", "codex", "")
	codex.Attributes[AttributeWeight] = "10"
	claude := nativeProtocolAuth("claude-1", "claude", "")
	opts := nativeProtocolOpts(sdktranslator.FormatClaude)
	opts.Headers = http.Header{"X-Session-Id": {"np-weighted-cold"}}
	picked, errPick := selector.Pick(context.Background(), "mixed", nativeProtocolTestModel, opts, []*Auth{codex, claude})
	if errPick != nil || picked == nil {
		t.Fatalf("pick=%v err=%v", picked, errPick)
	}
	if picked.ID != "claude-1" {
		t.Fatalf("cold weighted selection picked %s, want claude-1", picked.ID)
	}
}

// Alternating entry protocols with fresh sessions under affinity rotate every
// credential: the family filter must not reset another family's cursor.
func TestNativeProtocolAffinityRoundRobinAlternation(t *testing.T) {
	affinity := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: NewNativeProtocolPreferenceSelector(&RoundRobinSelector{}),
		TTL:      time.Hour,
	})
	defer affinity.Stop()
	manager := newNativeProtocolManager(t, affinity,
		nativeProtocolAuth("claude-1", "claude", ""),
		nativeProtocolAuth("claude-2", "claude", ""),
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("codex-2", "codex", ""))
	counts := map[string]int{}
	for i := 0; i < 20; i++ {
		source := sdktranslator.FormatClaude
		if i%2 == 1 {
			source = sdktranslator.FormatOpenAIResponse
		}
		opts := nativeProtocolOpts(source)
		opts.Headers = http.Header{"X-Session-Id": {fmt.Sprintf("np-alt-%d", i)}}
		auth, _, _, err := manager.pickNextMixed(context.Background(), []string{"codex", "claude"}, nativeProtocolTestModel, opts, map[string]struct{}{})
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		counts[auth.ID]++
	}
	for _, id := range []string{"claude-1", "claude-2", "codex-1", "codex-2"} {
		if counts[id] != 5 {
			t.Fatalf("credential %s picked %d times, want 5 (distribution %v)", id, counts[id], counts)
		}
	}
}

// NewManager wires the executor lookup automatically, so per-executor
// RequestToFormat overrides classify providers without manual injection.
func TestNativeProtocolManagerExecutorLookupAutoWired(t *testing.T) {
	manager := newNativeProtocolManager(t, nil,
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("kimi-1", "kimi", ""))
	manager.RegisterExecutor(&nativeProtocolOverrideExecutor{provider: "kimi", format: sdktranslator.FormatClaude})
	auth, _, _, err := manager.pickNextMixed(context.Background(), []string{"codex", "kimi"}, nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatClaude), map[string]struct{}{})
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if auth.ID != "kimi-1" {
		t.Fatalf("kimi in Claude mode should be preferred without manual injection, got %s", auth.ID)
	}
}

// Copilot routes are planned after selection, so its Claude models are matched
// by name: Claude requests prefer Copilot, OpenAI requests do not.
func TestNativeProtocolCopilotClassifiedByModel(t *testing.T) {
	const model = "claude-sonnet-4-5"
	manager := newNativeProtocolManagerForModel(t, nil, model,
		nativeProtocolAuth("copilot-1", "copilot", ""),
		nativeProtocolAuth("codex-1", "codex", ""))
	cases := []struct {
		source sdktranslator.Format
		want   string
	}{
		{sdktranslator.FormatClaude, "copilot-1"},
		{sdktranslator.FormatOpenAIResponse, "codex-1"},
	}
	for _, tc := range cases {
		auth, _, _, err := manager.pickNextMixed(context.Background(), []string{"copilot", "codex"}, model, nativeProtocolOpts(tc.source), map[string]struct{}{})
		if err != nil {
			t.Fatalf("source %s: %v", tc.source, err)
		}
		if auth.ID != tc.want {
			t.Fatalf("source %s picked %s, want %s", tc.source, auth.ID, tc.want)
		}
	}
}

// Vertex credentials with the per-credential interactions flag count as
// Interactions family, not Gemini family.
func TestNativeProtocolVertexInteractionsFlag(t *testing.T) {
	vertex := nativeProtocolAuth("vertex-1", "vertex", "")
	vertex.Attributes["interactions"] = "true"
	manager := newNativeProtocolManager(t, nil, vertex, nativeProtocolAuth("gemini-1", "gemini", ""))
	cases := []struct {
		source sdktranslator.Format
		want   string
	}{
		{sdktranslator.FormatInteractions, "vertex-1"},
		{sdktranslator.FormatGemini, "gemini-1"},
	}
	for _, tc := range cases {
		auth, _, _, err := manager.pickNextMixed(context.Background(), []string{"vertex", "gemini"}, nativeProtocolTestModel, nativeProtocolOpts(tc.source), map[string]struct{}{})
		if err != nil {
			t.Fatalf("source %s: %v", tc.source, err)
		}
		if auth.ID != tc.want {
			t.Fatalf("source %s picked %s, want %s", tc.source, auth.ID, tc.want)
		}
	}
}

func TestNativeProtocolPreferenceNilContext(t *testing.T) {
	selector := NewNativeProtocolPreferenceSelector(&RoundRobinSelector{})
	var nilCtx context.Context
	got, err := selector.Pick(nilCtx, "mixed", nativeProtocolTestModel, nativeProtocolOpts(sdktranslator.FormatClaude), []*Auth{
		nativeProtocolAuth("codex-1", "codex", ""),
		nativeProtocolAuth("claude-1", "claude", ""),
	})
	if err != nil || got == nil || got.ID != "claude-1" {
		t.Fatalf("nil context pick=%v err=%v", got, err)
	}
}

type nativeProtocolCountingSelector struct {
	RoundRobinSelector
	forgetCalls int
	stopCalls   int
}

func (s *nativeProtocolCountingSelector) ForgetAuth(string) { s.forgetCalls++ }
func (s *nativeProtocolCountingSelector) Stop()             { s.stopCalls++ }

// Wrapping a custom selector keeps ForgetAuth-only cleanup and Stop reachable.
func TestNativeProtocolForwardsOptionalMembers(t *testing.T) {
	custom := &nativeProtocolCountingSelector{}
	wrapped := NewNativeProtocolPreferenceSelector(custom)
	wrapped.ForgetAuthUpTo("x", 1, 1)
	if custom.forgetCalls != 1 {
		t.Fatalf("ForgetAuth calls = %d, want 1", custom.forgetCalls)
	}
	wrapped.Stop()
	if custom.stopCalls != 1 {
		t.Fatalf("Stop calls = %d, want 1", custom.stopCalls)
	}
}

// The scheduler classifies wrapped chains by their base strategy, not custom.
func TestSchedulerStrategyUnwrapsNativePreference(t *testing.T) {
	if got := newAuthScheduler(NewNativeProtocolPreferenceSelector(&WeightedRoundRobinSelector{})).strategy; got != schedulerStrategyWeightedRoundRobin {
		t.Fatalf("weighted strategy = %v, want weighted-round-robin", got)
	}
	if got := newAuthScheduler(NewNativeProtocolPreferenceSelector(&FillFirstSelector{})).strategy; got != schedulerStrategyFillFirst {
		t.Fatalf("fill-first strategy = %v, want fill-first", got)
	}
}
