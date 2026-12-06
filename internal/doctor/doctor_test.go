package doctor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/lanxinsource"
)

func findCheck(r Report, name string) Check {
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	return Check{}
}

func TestRunWarnsOnFreshInstall(t *testing.T) {
	dir := t.TempDir()
	cfg := &appconf.Config{
		Server: appconf.Server{Listen: "127.0.0.1:1"},
		Store:  appconf.Store{DSN: filepath.Join(dir, "data", "board.db")},
		Lanxin: appconf.Lanxin{StatePath: filepath.Join(dir, "sdk_state.json")},
		LLM:    appconf.LLM{APIKeyEnv: "TEST_LLM_KEY"},
	}
	report := Run(context.Background(), Deps{ConfigPath: "test.yaml", Cfg: cfg,
		Getenv: func(string) string { return "" }})
	if report.Failed() {
		t.Fatalf("fresh install should not fail: %+v", report)
	}
	for _, name := range []string{"data_dir", "database", "board_token", "lanxin_credentials", "daemon", "llm", "mcp"} {
		if got := findCheck(report, name); got.Status != StatusWarn && got.Status != StatusOK {
			t.Fatalf("%s status=%s detail=%s", name, got.Status, got.Detail)
		}
	}
}

func TestRunChecksDaemonWithToken(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "board-token")
	if err := os.WriteFile(tokenPath, []byte("test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Board-Token") != "test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"version":"v1.2.3"},"message":"success"}`))
	}))
	defer srv.Close()
	listen := strings.TrimPrefix(srv.URL, "http://")
	cfg := &appconf.Config{
		Server: appconf.Server{Listen: listen},
		Store:  appconf.Store{DSN: filepath.Join(dir, "data", "board.db")},
		Lanxin: appconf.Lanxin{StatePath: filepath.Join(dir, "sdk_state.json")},
		LLM:    appconf.LLM{APIKeyEnv: "TEST_LLM_KEY"},
	}
	report := Run(context.Background(), Deps{ConfigPath: "test.yaml", Cfg: cfg,
		Getenv: func(string) string { return "x" }})
	if got := findCheck(report, "daemon"); got.Status != StatusOK || !strings.Contains(got.Detail, "v1.2.3") {
		t.Fatalf("daemon check=%+v", got)
	}
	if got := findCheck(report, "llm"); got.Status != StatusOK || strings.Contains(got.Detail, "x=") {
		t.Fatalf("llm check should not leak value: %+v", got)
	}
}

func TestRunWarnsOnAuthReadError(t *testing.T) {
	dir := t.TempDir()
	cfg := &appconf.Config{
		Server: appconf.Server{Listen: "127.0.0.1:1"},
		Store:  appconf.Store{DSN: filepath.Join(dir, "data", "board.db")},
		Lanxin: appconf.Lanxin{StatePath: filepath.Join(dir, "sdk_state.json")},
		LLM:    appconf.LLM{APIKeyEnv: "TEST_LLM_KEY"},
	}
	report := Run(context.Background(), Deps{ConfigPath: "test.yaml", Cfg: cfg,
		AuthStatus: func() (lanxinsource.AuthStatus, error) { return lanxinsource.AuthStatus{}, errors.New("bad state") }})
	if report.Failed() {
		t.Fatalf("fresh/missing credential store should not fail doctor: %+v", report)
	}
	if got := findCheck(report, "auth"); got.Status != StatusWarn || !strings.Contains(got.Detail, "bad state") {
		t.Fatalf("auth check=%+v", got)
	}
}
