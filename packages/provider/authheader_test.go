package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// restoreCustomProviders snapshots the global custom-provider registry
// so a test that loads models.json does not leak into other tests.
func restoreCustomProviders(t *testing.T) {
	t.Helper()
	previous := CustomProviders()
	previousNonChat := NonChatModels()
	customProvidersMu.RLock()
	previousErrors := modelBaseURLErrors
	customProvidersMu.RUnlock()
	t.Cleanup(func() {
		customProvidersMu.Lock()
		customProviders = previous
		modelBaseURLErrors = previousErrors
		customProvidersMu.Unlock()
		setNonChatModels(previousNonChat)
	})
}

func TestLoadUserModelsReadsAuthHeader(t *testing.T) {
	restoreCustomProviders(t)
	path := filepath.Join(t.TempDir(), "models.json")
	err := os.WriteFile(path, []byte(`{
		"providers": {
			"inferway": {
				"baseUrl": "https://api.inferway.ai/v1",
				"api": "openai",
				"authHeader": "x-api-key",
				"models": [{"id": "qwen/qwen4-35b-a3b-uncensored"}]
			},
			"bad-header": {
				"baseUrl": "https://llm.example.com/v1",
				"authHeader": "not a header",
				"models": [{"id": "m1"}]
			},
			"keyless": {
				"baseUrl": "https://llm.example.com/v1",
				"auth": "none",
				"authHeader": "x-api-key",
				"models": [{"id": "m2"}]
			}
		}
	}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, warnings := LoadUserModelsWithWarnings(path)
	providers := CustomProviders()
	if cfg := providers["inferway"]; cfg.AuthHeader != "x-api-key" || cfg.NoAuth {
		t.Fatalf("inferway config = %+v, want AuthHeader x-api-key", cfg)
	}
	if cfg := providers["bad-header"]; cfg.AuthHeader != "" {
		t.Fatalf("bad-header config = %+v, want AuthHeader cleared", cfg)
	}
	if cfg := providers["keyless"]; cfg.AuthHeader != "" || !cfg.NoAuth {
		t.Fatalf("keyless config = %+v, want NoAuth with AuthHeader cleared", cfg)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, `provider "bad-header" has invalid authHeader`) ||
		!strings.Contains(joined, `provider "keyless" sets both auth none and authHeader`) {
		t.Fatalf("warnings = %v", warnings)
	}
}

func streamAuthHeaders(t *testing.T, client Client) http.Header {
	t.Helper()
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		w.Header().Set("content-type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	if c, ok := client.(*openaiClient); ok {
		c.baseURL = srv.URL + "/v1"
	} else {
		t.Fatalf("client type %T, want *openaiClient", client)
	}
	evs, err := client.Stream(context.Background(), Request{
		Model:    "qwen/qwen4-35b-a3b-uncensored",
		Messages: []Message{{Role: RoleUser, Content: []Content{TextBlock{Text: "hai"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range evs {
	}
	return <-got
}

func TestOpenAICompatAuthHeaderSendsKeyHeaderWithoutBearer(t *testing.T) {
	header := streamAuthHeaders(t,
		NewOpenAICompatWithAuthHeader("inferway", "stored-key", "https://api.inferway.ai/v1", "", "x-api-key"))
	if got := header.Get("x-api-key"); got != "stored-key" {
		t.Fatalf("x-api-key = %q, want stored credential", got)
	}
	if _, ok := header["Authorization"]; ok {
		t.Fatalf("Authorization header present: %q, want absent", header.Get("Authorization"))
	}
}

func TestOpenAICompatWithoutAuthHeaderStillSendsBearer(t *testing.T) {
	header := streamAuthHeaders(t,
		NewOpenAICompat("custom", "stored-key", "https://llm.example.com/v1", ""))
	if got := header.Get("Authorization"); got != "Bearer stored-key" {
		t.Fatalf("Authorization = %q, want Bearer stored-key", got)
	}
	if _, ok := header["X-Api-Key"]; ok {
		t.Fatalf("x-api-key header present: %q, want absent", header.Get("x-api-key"))
	}
}

func TestDiscoverCustomProviderUsesAuthHeader(t *testing.T) {
	restoreCustomProviders(t)
	var gotHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Clone()
		fmt.Fprint(w, `{"data":[{"id":"qwen/qwen4-35b-a3b-uncensored"}]}`)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "models.json")
	err := os.WriteFile(path, []byte(fmt.Sprintf(`{
		"providers": {
			"inferway": {
				"baseUrl": %q,
				"api": "openai",
				"authHeader": "x-api-key",
				"discover": true,
				"models": [{"id": "qwen/qwen4-35b-a3b-uncensored"}]
			}
		}
	}`, srv.URL+"/v1")), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, warnings := LoadUserModelsWithWarnings(path); len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}

	models, err := DiscoverCustomProvider(context.Background(), "inferway", srv.URL+"/v1", "stored-key")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
	if got := gotHeader.Get("x-api-key"); got != "stored-key" {
		t.Fatalf("discovery x-api-key = %q, want stored credential", got)
	}
	if _, ok := gotHeader["Authorization"]; ok {
		t.Fatalf("discovery Authorization present: %q, want absent", gotHeader.Get("Authorization"))
	}
}
