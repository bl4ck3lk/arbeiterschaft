package api_test

import (
	"context"
	"fmt"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestEnvironmentCredentialLifecycle(t *testing.T) {
	t.Setenv("APP_PROVIDER_KEY_ENVS", "TEST_PROVIDER_KEY")
	t.Setenv("TEST_PROVIDER_KEY", "first-secret")
	e := setup(t)
	code, out := e.call("POST", "/api/connections", map[string]any{"name": "env", "api_format": "openai", "base_url": "https://openrouter.ai/api", "key_env": "TEST_PROVIDER_KEY"})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := out["id"].(float64)
	e.call("POST", "/api/profiles", map[string]any{"name": "env", "connection_id": id, "model": "test"})
	p, err := e.rt.LoadProfile(context.Background(), "env")
	if err != nil || p.Key != "first-secret" {
		t.Fatalf("resolve: %v", err)
	}
	t.Setenv("TEST_PROVIDER_KEY", "second-secret")
	p, err = e.rt.LoadProfile(context.Background(), "env")
	if err != nil || p.Key != "second-secret" {
		t.Fatalf("rotation: %v", err)
	}
	t.Setenv("TEST_PROVIDER_KEY", "")
	if _, err = e.rt.LoadProfile(context.Background(), "env"); err == nil {
		t.Fatal("missing key accepted")
	}
	code, _ = e.call("POST", "/api/connections", map[string]any{"name": "blocked", "api_format": "openai", "base_url": "https://example.com", "key_env": "DATABASE_URL"})
	if code != 400 {
		t.Fatal("unexposed variable accepted")
	}
}

func TestProviderSetupSavesOnlyAfterToolTest(t *testing.T) {
	e := setup(t)
	in := map[string]any{"name": "guided", "api_format": "openai", "base_url": "https://openrouter.ai/api", "key": "secret", "model": "test", "action": "save"}
	code, out := e.call("POST", "/api/provider-setup", in)
	if code != 200 || out["ok"] != false {
		t.Fatalf("failed test: %d %v", code, out)
	}
	var n int
	e.rt.DB.QueryRow(context.Background(), "SELECT count(*) FROM connections").Scan(&n)
	if n != 0 {
		t.Fatal("failed test saved a connection")
	}
	e.script.Steps = []llm.Step{{ToolCalls: []llm.ToolCall{{ID: "1", Name: "connection_test", Args: []byte(`{"ok":true}`)}}}}
	code, out = e.call("POST", "/api/provider-setup", in)
	if code != 201 || out["ok"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	choice, err := e.rt.ChooseProfile(context.Background(), "main", "")
	if err != nil || choice.Name != "guided" {
		t.Fatalf("default: %v %v", choice, err)
	}
	code, _ = e.call("POST", "/api/provider-setup", in)
	if code != 409 {
		t.Fatal("duplicate setup accepted")
	}
}

func TestEnvironmentCredentialCannotMoveSilently(t *testing.T) {
	t.Setenv("APP_PROVIDER_KEY_ENVS", "TEST_PROVIDER_KEY")
	t.Setenv("TEST_PROVIDER_KEY", "private-value")
	e := setup(t)
	_, out := e.call("POST", "/api/connections", map[string]any{"name": "env", "api_format": "openai", "base_url": "https://openrouter.ai/api", "key_env": "TEST_PROVIDER_KEY"})
	path := fmt.Sprintf("/api/connections/%.0f", out["id"])
	code, _ := e.call("PUT", path, map[string]any{"name": "env", "base_url": "https://example.com"})
	if code != 400 {
		t.Fatal("credential moved without reassignment")
	}
	code, _ = e.call("PUT", path, map[string]any{"name": "env", "base_url": "https://openrouter.ai/api", "key_env": "TEST_PROVIDER_KEY", "key": "other"})
	if code != 400 {
		t.Fatal("mixed credential sources accepted")
	}
	resp, err := http.Get(e.srv.URL + "/api/connections")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(b), "private-value") || !strings.Contains(string(b), `"key_available":true`) {
		t.Fatalf("unsafe or incorrect credential status: %s", b)
	}
	code, _ = e.call("PUT", path, map[string]any{"name": "env", "base_url": "https://openrouter.ai/api", "key": "stored-value"})
	if code != 200 {
		t.Fatal("switch to stored key failed")
	}
	var envName string
	var sealed []byte
	e.rt.DB.QueryRow(context.Background(), "SELECT key_env,key_ciphertext FROM connections").Scan(&envName, &sealed)
	if envName != "" || len(sealed) == 0 {
		t.Fatal("credential source not switched")
	}
	code, _ = e.call("PUT", path, map[string]any{"name": "env", "base_url": "https://openrouter.ai/api", "key_env": "TEST_PROVIDER_KEY"})
	if code != 200 {
		t.Fatal("switch to environment failed")
	}
	e.rt.DB.QueryRow(context.Background(), "SELECT key_env,key_ciphertext FROM connections").Scan(&envName, &sealed)
	if envName != "TEST_PROVIDER_KEY" || sealed != nil {
		t.Fatal("stored credential retained")
	}
}

func TestGuidedEnvironmentSetupPreservesDefault(t *testing.T) {
	t.Setenv("APP_PROVIDER_KEY_ENVS", "TEST_PROVIDER_KEY")
	t.Setenv("TEST_PROVIDER_KEY", "private-value")
	e := setup(t)
	e.rt.DB.Exec(context.Background(), `INSERT INTO settings(key,value) VALUES('default_profile','existing')`)
	e.script.Steps = []llm.Step{{ToolCalls: []llm.ToolCall{{ID: "1", Name: "connection_test", Args: []byte(`{"ok":true}`)}}}}
	code, out := e.call("POST", "/api/provider-setup", map[string]any{"name": "guided", "api_format": "openai", "base_url": "https://openrouter.ai/api", "key_env": "TEST_PROVIDER_KEY", "model": "test", "action": "save"})
	if code != 201 {
		t.Fatalf("setup: %d %v", code, out)
	}
	var def, name string
	var sealed []byte
	e.rt.DB.QueryRow(context.Background(), `SELECT value FROM settings WHERE key='default_profile'`).Scan(&def)
	e.rt.DB.QueryRow(context.Background(), `SELECT key_env,key_ciphertext FROM connections`).Scan(&name, &sealed)
	if def != "existing" || name != "TEST_PROVIDER_KEY" || sealed != nil {
		t.Fatal("default or credential source changed")
	}
	if len(e.keysSeen) != 1 || e.keysSeen[0] != "private-value|test" {
		t.Fatal("test did not use environment credential")
	}
}
