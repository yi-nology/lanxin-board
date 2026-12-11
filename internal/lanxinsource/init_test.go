package lanxinsource

import (
	"os"
	"path/filepath"
	"testing"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"

	"lanxin-board/internal/appconf"
)

func TestInitCredentialsWritesAndVerifies(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "credentials.json")
	cfg := appconf.Lanxin{StatePath: statePath}
	in := InitInput{
		AppID:         "app-1",
		AppSecret:     "sec-1",
		APIGatewayURL: "https://gw.example/v1",
		PassportURL:   "https://pp.example",
	}
	gotPath, err := InitCredentials(cfg, in)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != statePath {
		t.Fatalf("state path = %q, want %q", gotPath, statePath)
	}
	assertMode0600(t, statePath)
	store, err := newCredentialStoreForInit(statePath, "default")
	if err != nil {
		t.Fatal(err)
	}
	creds, err := store.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if creds["app_id"] != "app-1" {
		t.Fatalf("app_id round-trip failed: %q", creds["app_id"])
	}
	if creds["app_secret"] != "sec-1" {
		t.Fatalf("app_secret round-trip failed: %q", creds["app_secret"])
	}
	if creds["redirect_uri"] != "http://localhost:8765" {
		t.Fatalf("redirect_uri = %q, want default", creds["redirect_uri"])
	}
}

func TestInitCredentialsRejectsInvalidInput(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "credentials.json")
	cfg := appconf.Lanxin{StatePath: statePath}
	cases := []struct {
		name string
		in   InitInput
	}{
		{"missing app id", InitInput{AppSecret: "s", APIGatewayURL: "https://g.example", PassportURL: "https://p.example"}},
		{"missing secret", InitInput{AppID: "a", AppSecret: "", APIGatewayURL: "https://g.example", PassportURL: "https://p.example"}},
		{"missing gateway", InitInput{AppID: "a", AppSecret: "s", APIGatewayURL: "", PassportURL: "https://p.example"}},
		{"missing passport", InitInput{AppID: "a", AppSecret: "s", APIGatewayURL: "https://g.example", PassportURL: ""}},
		{"bad gateway url", InitInput{AppID: "a", AppSecret: "s", APIGatewayURL: "not-a-url", PassportURL: "https://p.example"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := InitCredentials(cfg, tc.in)
			if err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
			if _, err := os.Stat(statePath); !os.IsNotExist(err) {
				t.Fatalf("%s: must not write file on invalid input", tc.name)
			}
		})
	}
}

func newCredentialStoreForInit(path, profile string) (*lansenger.CredentialStore, error) {
	return lansenger.NewCredentialStore(path, profile)
}
