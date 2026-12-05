package lanxinsource

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"

	"lanxin-board/internal/appconf"
)

func TestAuthorizeURLContainsAppAndRedirect(t *testing.T) {
	cfg := lansenger.NewConfig("app-1", "s")
	cfg.PassportURL = "https://passport.example.com"
	src := &sdkSource{client: lansenger.NewClientWithConfig(cfg)}
	u := src.AuthorizeURLWith("http://localhost:8765", "st-1")
	if !strings.Contains(u, "passport.example.com/oauth2/authorize") ||
		!strings.Contains(u, "appid=app-1") ||
		!strings.Contains(u, "state=st-1") ||
		!strings.Contains(u, "response_type=code") {
		t.Fatalf("bad authorize url: %s", u)
	}
}

func TestRedirectURIFallsBackWithoutStore(t *testing.T) {
	src := &sdkSource{client: lansenger.NewClientWithConfig(lansenger.NewConfig("app-1", "s"))}
	if got := src.RedirectURI(); got != "http://localhost:8765" {
		t.Fatalf("redirect_uri = %q, want http://localhost:8765", got)
	}
}

func TestAuthorizeURLUsesStoredRedirect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := lansenger.NewCredentialStore(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCredentials("app-1", "s", "", "https://passport.example.com", "http://localhost:9000/cb"); err != nil {
		t.Fatal(err)
	}
	src, err := New(appconf.Lanxin{StatePath: path, Profile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if got := src.RedirectURI(); got != "http://localhost:9000/cb" {
		t.Fatalf("redirect_uri = %q, want stored value", got)
	}
	u := src.AuthorizeURL("st-2")
	if !strings.Contains(u, "redirect_uri=http%3A%2F%2Flocalhost%3A9000%2Fcb") ||
		!strings.Contains(u, "state=st-2") {
		t.Fatalf("authorize url does not use stored redirect: %s", u)
	}
}

func TestExchangeCodeSavesTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/apptoken/create" {
			w.Write([]byte(`{"errCode":0,"data":{"appToken":"at","expiresIn":7200}}`))
			return
		}
		if r.URL.Path == "/v2/user_token/create" {
			w.Write([]byte(`{"errCode":0,"data":{"userToken":"ut-2","expiresIn":7200,"refreshToken":"rt-2","refreshExpiresIn":2592000,"staffId":"s-2"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfg := lansenger.NewConfig("app", "secret")
	cfg.APIGatewayURL = srv.URL
	cfg.PassportURL = srv.URL
	src := &sdkSource{client: lansenger.NewClientWithConfig(cfg)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := src.Exchange(ctx, "code-1"); err != nil {
		t.Fatal(err)
	}
	// R9: 必须断言换取到的 token 值，方法值非 nil 不能证明兑换成功。
	tok, err := src.client.GetUserToken(ctx)
	if err != nil {
		t.Fatalf("get user token: %v", err)
	}
	if tok != "ut-2" {
		t.Fatalf("user token = %q, want ut-2", tok)
	}
}
