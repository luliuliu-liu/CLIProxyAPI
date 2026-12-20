package cliproxy

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type noopNativeProtocolServiceExecutor struct {
	provider string
	picked   *[]string
}

func (e noopNativeProtocolServiceExecutor) Identifier() string { return e.provider }

func (e noopNativeProtocolServiceExecutor) Execute(_ context.Context, auth *coreauth.Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	if e.picked != nil && auth != nil {
		*e.picked = append(*e.picked, auth.ID)
	}
	return cliproxyexecutor.Response{Payload: []byte(`{"ok":true}`)}, nil
}

func (e noopNativeProtocolServiceExecutor) ExecuteStream(context.Context, *coreauth.Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return nil, nil
}

func (e noopNativeProtocolServiceExecutor) Refresh(_ context.Context, auth *coreauth.Auth) (*coreauth.Auth, error) {
	return auth, nil
}

func (e noopNativeProtocolServiceExecutor) CountTokens(context.Context, *coreauth.Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, nil
}

func (e noopNativeProtocolServiceExecutor) HttpRequest(context.Context, *coreauth.Auth, *http.Request) (*http.Response, error) {
	return nil, nil
}

// The service-built selector chain (with and without session affinity) keeps
// the family tie-break and fair rotation across alternating entry protocols.
func TestServiceNativeProtocolProductionChain(t *testing.T) {
	const model = "np-service-model"
	for _, affinity := range []bool{false, true} {
		t.Run(fmt.Sprintf("affinity=%t", affinity), func(t *testing.T) {
			ctx := coreauth.WithSkipPersist(t.Context())
			manager := coreauth.NewManager(nil, nil, nil)
			manager.SetRetryConfig(0, 0, 0)
			var picked []string
			manager.RegisterExecutor(noopNativeProtocolServiceExecutor{provider: "codex", picked: &picked})
			manager.RegisterExecutor(noopNativeProtocolServiceExecutor{provider: "claude", picked: &picked})
			service := &Service{coreManager: manager}
			cfg := &internalconfig.Config{
				Routing: internalconfig.RoutingConfig{
					Strategy:        "round-robin",
					SessionAffinity: affinity,
				},
			}
			if !service.applyManagerConfig(ctx, configCommit{cfg: cfg, sequence: 1}) {
				t.Fatal("applyManagerConfig failed")
			}
			for _, spec := range []struct{ id, provider string }{
				{"claude-1", "claude"}, {"claude-2", "claude"},
				{"codex-1", "codex"}, {"codex-2", "codex"},
			} {
				registry.GetGlobalRegistry().RegisterClient(spec.id, spec.provider, []*registry.ModelInfo{{ID: model, SourceModelID: model}})
				t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(spec.id) })
				auth := &coreauth.Auth{
					ID:         spec.id,
					Provider:   spec.provider,
					Status:     coreauth.StatusActive,
					Metadata:   map[string]any{"disable_cooling": true},
					Attributes: map[string]string{"api_key": "key-" + spec.id},
				}
				if _, err := manager.Register(ctx, auth); err != nil {
					t.Fatalf("register %s: %v", spec.id, err)
				}
			}
			counts := map[string]int{}
			for i := 0; i < 20; i++ {
				source := sdktranslator.FormatClaude
				if i%2 == 1 {
					source = sdktranslator.FormatOpenAIResponse
				}
				opts := cliproxyexecutor.Options{SourceFormat: source}
				if affinity {
					opts.Headers = http.Header{"X-Session-Id": {fmt.Sprintf("np-service-%d", i)}}
				}
				if _, errExec := manager.Execute(ctx, []string{"codex", "claude"}, cliproxyexecutor.Request{Model: model}, opts); errExec != nil {
					t.Fatalf("request %d: %v", i, errExec)
				}
				if len(picked) != i+1 {
					t.Fatalf("request %d selected %d credentials", i, len(picked))
				}
				id := picked[i]
				wantPrefix := "claude-"
				if source == sdktranslator.FormatOpenAIResponse {
					wantPrefix = "codex-"
				}
				if !strings.HasPrefix(id, wantPrefix) {
					t.Fatalf("request %d (%s) routed to %s, want a %s credential", i, source, id, wantPrefix)
				}
				counts[id]++
			}
			for _, id := range []string{"claude-1", "claude-2", "codex-1", "codex-2"} {
				if counts[id] != 5 {
					t.Fatalf("credential %s served %d requests, want 5 (distribution %v)", id, counts[id], counts)
				}
			}
		})
	}
}
