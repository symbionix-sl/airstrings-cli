package workspace

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveEnvUsesKeyStoredForThatEnvironment(t *testing.T) {
	var lastKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastKey = r.Header.Get("X-API-Key")
		w.Write([]byte(`{"data":[{"id":"env_a","name":"staging"},{"id":"env_b","name":"qa"},{"id":"env_c","name":"production"}]}`))
	}))
	defer srv.Close()
	cfg := &WorkspaceConfig{ProjectID: "proj_x", ActiveEnv: "env_a", Credentials: []Credential{
		{APIKey: "key-a", BaseURL: srv.URL, EnvID: "env_a", EnvName: "staging"},
		{APIKey: "key-b", BaseURL: srv.URL, EnvID: "env_b", EnvName: "qa"},
	}}
	for _, tt := range []struct{ name, env, key string }{
		{"", "env_a", "key-a"}, {"QA", "env_b", "key-b"}, {"env_b", "env_b", "key-b"}, {"production", "env_c", "key-a"},
	} {
		c, env, err := ResolveEnv(cfg, tt.name)
		if err != nil {
			t.Fatalf("%q: %v", tt.name, err)
		}
		c.ListEnvironments()
		if env.ID != tt.env || c.EnvID() != tt.env || lastKey != tt.key {
			t.Errorf("%q: env = %s, client env = %s, key = %s", tt.name, env.ID, c.EnvID(), lastKey)
		}
	}
	if _, _, err := ResolveEnv(cfg, "nope"); err == nil {
		t.Error("unknown environment accepted")
	}
}
