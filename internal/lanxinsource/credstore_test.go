package lanxinsource

// 凭证备份/恢复的验收测试：全部使用 t.TempDir 与合成 JSON，不接触
// ~/.lansenger 或 ~/.lanxin-board，也不包含任何真实 token。

import (
	"os"
	"path/filepath"
	"testing"
)

// validBackup 是合成备份：default profile 具备完整 app 凭证与端点配置。
const validBackup = `{"profiles":{"default":{"app_id":"app-x","app_secret":"secret-y",` +
	`"api_gateway_url":"https://gw.example/v1","passport_url":"https://passport.example",` +
	`"redirect_uri":"http://localhost:8765","encoding_key":"enc-1"}},` +
	`"active_profile":"default"}`

func writeSynthetic(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertMode0600(t *testing.T, path string) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != 0o600 {
		t.Fatalf("%s mode=%o, want 600", path, got)
	}
}

// TestEnsureCredentialBackupRestoresMissingState：state 缺失 + 合法备份 →
// 逐字节恢复、0600、返回 true。
func TestEnsureCredentialBackupRestoresMissingState(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "sdk_state.json")
	backupPath := writeSynthetic(t, dir, "credential-backup.json", validBackup)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "")
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("expected restored=true")
	}
	if got := readFile(t, statePath); got != validBackup {
		t.Fatalf("restored content mismatch:\n got %q\nwant %q", got, validBackup)
	}
	assertMode0600(t, statePath)
}

// TestEnsureCredentialBackupSkipsCompleteState：state 已有 app 凭证 → 不恢复、
// 不改文件；BackupCredentials 写出与 state 完全一致的 0600 备份。
func TestEnsureCredentialBackupSkipsCompleteState(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json", validBackup)
	backupPath := filepath.Join(dir, "credential-backup.json")
	before := readFile(t, statePath)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if restored {
		t.Fatal("expected restored=false for complete state")
	}
	if got := readFile(t, statePath); got != before {
		t.Fatal("EnsureCredentialBackup must not touch a complete state file")
	}

	if err := BackupCredentials(statePath, backupPath); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, backupPath); got != before {
		t.Fatal("backup must be byte-identical to state")
	}
	assertMode0600(t, backupPath)
}

// TestEnsureCredentialBackupMergesMissingSecret：state 的 app_secret 丢失但
// user_token 等仍在 → 合并式恢复 app_id/app_secret，保留 user_token。
func TestEnsureCredentialBackupMergesMissingSecret(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json",
		`{"profiles":{"default":{"app_id":"app-old","app_secret":"",`+
			`"user_token":"ut-1","refresh_token":"rt-1","staff_id":"s-1",`+
			`"redirect_uri":"http://localhost:9999"}},`+
			`"active_profile":"default"}`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", validBackup)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "")
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("expected restored=true")
	}
	root, ok := readJSONObject(statePath)
	if !ok {
		t.Fatal("merged state is not valid JSON")
	}
	p, ok := profileObject(root, "default")
	if !ok {
		t.Fatal("merged state lost default profile")
	}
	if p["app_id"] != "app-x" || p["app_secret"] != "secret-y" {
		t.Fatalf("app credentials not restored: %v/%v", p["app_id"], p["app_secret"])
	}
	if p["user_token"] != "ut-1" || p["refresh_token"] != "rt-1" || p["staff_id"] != "s-1" {
		t.Fatalf("user fields lost in merge: user_token=%v refresh_token=%v staff_id=%v",
			p["user_token"], p["refresh_token"], p["staff_id"])
	}
	// 当前非空的 redirect_uri 必须保留，不被备份覆盖。
	if p["redirect_uri"] != "http://localhost:9999" {
		t.Fatalf("redirect_uri overwritten: %v", p["redirect_uri"])
	}
	// 当前为空/缺失的端点由备份补齐。
	if p["api_gateway_url"] != "https://gw.example/v1" || p["encoding_key"] != "enc-1" {
		t.Fatalf("endpoint fields not filled: %v/%v", p["api_gateway_url"], p["encoding_key"])
	}
	if root["active_profile"] != "default" {
		t.Fatalf("active_profile lost: %v", root["active_profile"])
	}
	assertMode0600(t, statePath)
}

// TestEnsureCredentialBackupWholeFileOnUnparseableState：state 不可解析 → 用
// 备份原文整文件恢复。
func TestEnsureCredentialBackupWholeFileOnUnparseableState(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json", `{"profiles":{"default":`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", validBackup)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("expected restored=true")
	}
	if got := readFile(t, statePath); got != validBackup {
		t.Fatalf("unparseable state must be replaced by backup bytes:\n got %q", got)
	}
	assertMode0600(t, statePath)
}

// TestEnsureCredentialBackupNoopWithoutBackup：state/backup 都缺失 → false,nil
// 且不创建任何文件。
func TestEnsureCredentialBackupNoopWithoutBackup(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "sdk_state.json")
	backupPath := filepath.Join(dir, "credential-backup.json")

	restored, err := EnsureCredentialBackup(statePath, backupPath, "")
	if err != nil {
		t.Fatal(err)
	}
	if restored {
		t.Fatal("expected restored=false")
	}
	for _, p := range []string{statePath, backupPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must not be created (err=%v)", p, err)
		}
	}
}

// TestBackupCredentialsKeepsExistingBackupOnBadState：state 不可解析 → 不覆盖
// 已有备份。
func TestBackupCredentialsKeepsExistingBackupOnBadState(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json", `not-json{`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", validBackup)

	if err := BackupCredentials(statePath, backupPath); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, backupPath); got != validBackup {
		t.Fatalf("existing backup was clobbered by a bad state: %q", got)
	}
}

// TestStatePathHonorsConfiguredPath：非空配置原样返回，不做 ~ 重展开。
func TestStatePathHonorsConfiguredPath(t *testing.T) {
	got, err := StatePath("~/custom/state.json")
	if err != nil {
		t.Fatal(err)
	}
	if got != "~/custom/state.json" {
		t.Fatalf("configured path must be returned as-is, got %q", got)
	}
}
