package doctor

import (
	"context"
	"errors"
	"net"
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

func TestPortCheck(t *testing.T) {
	// 被占用端口（本看板未健康时）→ WARN；本看板自身占用 → OK。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg := &appconf.Config{Server: appconf.Server{Listen: ln.Addr().String()}}
	d := Deps{Cfg: cfg}
	if got := portCheck(d, false); got.Status != StatusWarn {
		t.Fatalf("occupied port: %+v, want warn", got)
	}
	if got := portCheck(d, true); got.Status != StatusOK {
		t.Fatalf("own daemon: %+v, want ok", got)
	}
	// 空闲端口 → OK（127.0.0.1:1 连接被拒，等价未监听）。
	cfg.Server.Listen = "127.0.0.1:1"
	if got := portCheck(d, false); got.Status != StatusOK {
		t.Fatalf("free port: %+v, want ok", got)
	}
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

// TestForeignHealthNotMistakenForOwnDaemon：同端口的其他服务也可能应答
// /api/health 且 code=0（实测踩到），没有 version 字段时不能认作本看板，
// 否则 port 检查会把“被别人占用”误报成“本看板实例占用”。
func TestForeignHealthNotMistakenForOwnDaemon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "board-token")
	if err := os.WriteFile(tokenPath, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := strings.TrimPrefix(srv.URL, "http://")
	cfg := &appconf.Config{Server: appconf.Server{Listen: addr}}
	d := Deps{Cfg: cfg, HTTPClient: srv.Client()}
	got := daemonCheck(context.Background(), d, tokenPath)
	if got.Status != StatusWarn {
		t.Fatalf("foreign health: %+v, want warn", got)
	}
	if pc := portCheck(d, got.Status == StatusOK); pc.Status != StatusWarn {
		t.Fatalf("port with foreign occupant: %+v, want warn", pc)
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

// TestRunCredentialsMissingSuggestsInit：缺凭证时 doctor 必须指向
// lanxin-board auth init（不再要求先装 lansenger CLI）。
func TestRunCredentialsMissingSuggestsInit(t *testing.T) {
	dir := t.TempDir()
	cfg := &appconf.Config{
		Server: appconf.Server{Listen: "127.0.0.1:1"},
		Store:  appconf.Store{DSN: filepath.Join(dir, "data", "board.db")},
		Lanxin: appconf.Lanxin{StatePath: filepath.Join(dir, "credentials.json")},
	}
	report := Run(context.Background(), Deps{ConfigPath: "test.yaml", Cfg: cfg,
		Getenv: func(string) string { return "" }})
	c := findCheck(report, "lanxin_credentials")
	if c.Status != StatusWarn {
		t.Fatalf("status=%s detail=%s, want warn", c.Status, c.Detail)
	}
	if !strings.Contains(c.Detail, "auth init") {
		t.Fatalf("detail=%q, want mention of auth init", c.Detail)
	}
}
