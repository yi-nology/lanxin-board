package lanxinsource

// 凭证备份/恢复的验收测试：全部使用 t.TempDir 与合成 JSON，不接触
// ~/.lansenger 或 ~/.lanxin-board，也不包含任何真实 token。

import (
	"os"
	"path/filepath"
	"testing"

	"lanxin-board/internal/appconf"
)

// validBackup 是合成备份：default profile 具备完整 app 凭证与端点配置。
const validBackup = `{"profiles":{"default":{"app_id":"app-x","app_secret":"secret-y",` +
	`"api_gateway_url":"https://gw.example/v1","passport_url":"https://passport.example",` +
	`"redirect_uri":"http://localhost:8765","encoding_key":"enc-1"}},` +
	`"active_profile":"default"}`

// backupWithTokens 是带 app 凭证与用户 token 的合成备份；user_tokens 为对象、
// 到期时间为数字，覆盖非字符串字段的合并路径。
const backupWithTokens = `{"profiles":{"default":{"app_id":"app-x","app_secret":"secret-y",` +
	`"api_gateway_url":"https://gw.example/v1",` +
	`"user_token":"ut-backup","refresh_token":"rt-backup","staff_id":"s-9",` +
	`"user_tokens":{"s-9":{"user_token":"ut-backup","refresh_token":"rt-backup"}},` +
	`"user_token_expiry":1700000000,"refresh_token_expiry":1800000000}},` +
	`"active_profile":"default"}`

// backupWithFlatTokens 是只带 flat token（无 user_tokens）的旧式合成备份。
const backupWithFlatTokens = `{"profiles":{"default":{"app_id":"app-x","app_secret":"secret-y",` +
	`"api_gateway_url":"https://gw.example/v1",` +
	`"user_token":"ut-flat-old","refresh_token":"rt-flat-old","staff_id":"s-old",` +
	`"user_token_expiry":1600000000,"refresh_token_expiry":1700000000}},` +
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

// TestEnsureCredentialBackupRestoresUserTokens：state 已有 app 凭证但完全
// 没有 token，备份同时带 nested user_tokens 与 flat token → 按整套恢复，
// 只恢复 nested；flat 字段保持缺失/为空（避免 SDK 优先 stale flat）；
// app 凭证保持当前值不被备份覆盖。
func TestEnsureCredentialBackupRestoresUserTokens(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json",
		`{"profiles":{"default":{"app_id":"app-cur","app_secret":"secret-cur"}},`+
			`"active_profile":"default"}`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", backupWithTokens)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("expected restored=true for missing tokens")
	}
	root, ok := readJSONObject(statePath)
	if !ok {
		t.Fatal("merged state is not valid JSON")
	}
	p, ok := profileObject(root, "default")
	if !ok {
		t.Fatal("merged state lost default profile")
	}
	tokens, ok := p["user_tokens"].(map[string]any)
	if !ok || len(tokens) == 0 {
		t.Fatalf("user_tokens not restored: %v", p["user_tokens"])
	}
	nested, _ := tokens["s-9"].(map[string]any)
	if nested["user_token"] != "ut-backup" || nested["refresh_token"] != "rt-backup" {
		t.Fatalf("nested tokens wrong: %v", tokens)
	}
	for _, k := range flatTokenFields {
		if v, ok := p[k]; ok && !isMissingValue(v) {
			t.Fatalf("flat token field %s must stay absent/empty after nested restore: %v", k, v)
		}
	}
	// 当前已有 app 凭证不得被备份覆盖。
	if p["app_id"] != "app-cur" || p["app_secret"] != "secret-cur" {
		t.Fatalf("current app credentials overwritten: %v/%v", p["app_id"], p["app_secret"])
	}
	assertMode0600(t, statePath)
}

// TestEnsureCredentialBackupKeepsCurrentTokens：当前只有 refresh_token（任一
// token 素材）时，不得从备份补任何 token 字段——否则会拼出 flat 旧值 +
// nested 新值的混合集合。app 凭证齐全时快速路径直接跳过合并。
func TestEnsureCredentialBackupKeepsCurrentTokens(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json",
		`{"profiles":{"default":{"app_id":"app-cur","app_secret":"secret-cur",`+
			`"refresh_token":"rt-current"}},"active_profile":"default"}`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", backupWithTokens)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if restored {
		t.Fatal("profile with any token material must not receive backup tokens")
	}
	root, ok := readJSONObject(statePath)
	if !ok {
		t.Fatal("state is not valid JSON")
	}
	p, _ := profileObject(root, "default")
	if p["refresh_token"] != "rt-current" {
		t.Fatalf("current refresh_token overwritten: %v", p["refresh_token"])
	}
	for _, k := range []string{"user_token", "staff_id", "user_tokens"} {
		if v, ok := p[k]; ok && !isMissingValue(v) {
			t.Fatalf("token field %s must not be added from backup: %v", k, v)
		}
	}
}

// TestEnsureCredentialBackupUnitMergeKeepsNestedOverFlatBackup：当前 nested
// token 齐全、备份是旧 flat 集合（app_secret 缺失触发合并）→ nested 保持不变，
// flat 字段不补（避免 SDK 优先 stale flat）；app 凭证按原有规则成对恢复。
func TestEnsureCredentialBackupUnitMergeKeepsNestedOverFlatBackup(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json",
		`{"profiles":{"default":{"app_id":"app-cur","app_secret":"",`+
			`"user_tokens":{"s-fresh":{"user_token":"ut-fresh","refresh_token":"rt-fresh"}}}},`+
			`"active_profile":"default"}`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", backupWithFlatTokens)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("expected restored=true for missing app secret")
	}
	root, ok := readJSONObject(statePath)
	if !ok {
		t.Fatal("merged state is not valid JSON")
	}
	p, _ := profileObject(root, "default")
	tokens, ok := p["user_tokens"].(map[string]any)
	if !ok || len(tokens) != 1 {
		t.Fatalf("current user_tokens changed: %v", p["user_tokens"])
	}
	nested, _ := tokens["s-fresh"].(map[string]any)
	if nested["user_token"] != "ut-fresh" || nested["refresh_token"] != "rt-fresh" {
		t.Fatalf("current nested tokens changed: %v", tokens)
	}
	for _, k := range flatTokenFields {
		if v, ok := p[k]; ok && !isMissingValue(v) {
			t.Fatalf("stale flat %s must not shadow nested tokens: %v", k, v)
		}
	}
	if p["app_id"] != "app-x" || p["app_secret"] != "secret-y" {
		t.Fatalf("app credentials not restored as before: %v/%v", p["app_id"], p["app_secret"])
	}
}

// TestEnsureCredentialBackupUnitMergeRestoresFlatOnlyFallback：当前没有 token、
// 备份只有 flat token → 恢复整套 flat 字段，不凭空造 nested。
func TestEnsureCredentialBackupUnitMergeRestoresFlatOnlyFallback(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json",
		`{"profiles":{"default":{"app_id":"app-cur","app_secret":"secret-cur"}},`+
			`"active_profile":"default"}`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", backupWithFlatTokens)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("expected restored=true for missing tokens")
	}
	root, ok := readJSONObject(statePath)
	if !ok {
		t.Fatal("merged state is not valid JSON")
	}
	p, _ := profileObject(root, "default")
	if p["user_token"] != "ut-flat-old" || p["refresh_token"] != "rt-flat-old" || p["staff_id"] != "s-old" {
		t.Fatalf("flat token set not restored: user_token=%v refresh_token=%v staff_id=%v",
			p["user_token"], p["refresh_token"], p["staff_id"])
	}
	if p["user_token_expiry"] != float64(1600000000) || p["refresh_token_expiry"] != float64(1700000000) {
		t.Fatalf("flat expiries not restored: %v/%v", p["user_token_expiry"], p["refresh_token_expiry"])
	}
	if _, ok := p["user_tokens"]; ok {
		t.Fatalf("nested user_tokens must not be invented: %v", p["user_tokens"])
	}
}

// TestEnsureCredentialBackupUnitMergeKeepsFlatOverNestedBackup：当前 flat 对
// 齐全、备份是旧 nested 集合（app_secret 缺失触发合并）→ flat 保持不变，
// 不新增 nested；app 凭证按原有规则成对恢复。
func TestEnsureCredentialBackupUnitMergeKeepsFlatOverNestedBackup(t *testing.T) {
	dir := t.TempDir()
	statePath := writeSynthetic(t, dir, "sdk_state.json",
		`{"profiles":{"default":{"app_id":"app-cur","app_secret":"",`+
			`"user_token":"ut-flat-fresh","refresh_token":"rt-flat-fresh","staff_id":"s-fresh"}},`+
			`"active_profile":"default"}`)
	backupPath := writeSynthetic(t, dir, "credential-backup.json", backupWithTokens)

	restored, err := EnsureCredentialBackup(statePath, backupPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("expected restored=true for missing app secret")
	}
	root, ok := readJSONObject(statePath)
	if !ok {
		t.Fatal("merged state is not valid JSON")
	}
	p, _ := profileObject(root, "default")
	if p["user_token"] != "ut-flat-fresh" || p["refresh_token"] != "rt-flat-fresh" || p["staff_id"] != "s-fresh" {
		t.Fatalf("current flat tokens changed: user_token=%v refresh_token=%v staff_id=%v",
			p["user_token"], p["refresh_token"], p["staff_id"])
	}
	if _, ok := p["user_tokens"]; ok {
		t.Fatalf("stale nested user_tokens must not be added: %v", p["user_tokens"])
	}
	if p["app_id"] != "app-x" || p["app_secret"] != "secret-y" {
		t.Fatalf("app credentials not restored as before: %v/%v", p["app_id"], p["app_secret"])
	}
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

// TestStatePathDefaultsToBoardCredentials：空配置时默认凭证库在 board 自己
// 的数据目录（不再是 lansenger CLI 共享的 ~/.lansenger/sdk_state.json）。
func TestStatePathDefaultsToBoardCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err := StatePath("")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".lanxin-board", "credentials.json")
	if got != want {
		t.Fatalf("default state path = %q, want %q", got, want)
	}
}

// TestNewResolvesDefaultStatePath：cfg.StatePath 为空时，New 必须先解析出
// board 默认凭证库路径再交给 SDK，否则 SDK 会退回自己的内置默认
// ~/.lansenger/sdk_state.json，导致「装好了却读不到凭证」。
func TestNewResolvesDefaultStatePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	statePath := filepath.Join(home, ".lanxin-board", "credentials.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte(validBackup), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := New(appconf.Lanxin{})
	if err != nil {
		t.Fatalf("New with default state path: %v", err)
	}
	if got := src.store.Path(); got != statePath {
		t.Fatalf("store path = %q, want %q", got, statePath)
	}
}

// legacyWithCreds 模拟 lansenger CLI 共享凭证库：default profile 有完整
// app 凭证与用户 token（nested 形式，与真实 sdk_state.json 一致）。
const legacyWithCreds = `{"profiles":{"default":{"app_id":"app-legacy","app_secret":"sec-legacy",` +
	`"api_gateway_url":"https://gw-legacy/v1","passport_url":"https://pp-legacy",` +
	`"redirect_uri":"http://localhost:8765",` +
	`"user_tokens":{"s-7":{"user_token":"ut-legacy","refresh_token":"rt-legacy"}}}},` +
	`"active_profile":"default"}`

// TestMigrateLegacyStateCopiesLegacyWhenNewMissing：新库不存在而旧库有完整
// app 凭证 → 整文件复制（含 token，授权不丢）；旧库原样保留（CLI 共存）；
// 新库 0600。
func TestMigrateLegacyStateCopiesLegacyWhenNewMissing(t *testing.T) {
	dir := t.TempDir()
	legacyPath := writeSynthetic(t, dir, "sdk_state.json", legacyWithCreds)
	newPath := filepath.Join(dir, "credentials.json")

	migrated, err := MigrateLegacyState(newPath, legacyPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !migrated {
		t.Fatal("expected migration to happen")
	}
	if got := readFile(t, newPath); got != legacyWithCreds {
		t.Fatalf("migrated content mismatch: %q", got)
	}
	assertMode0600(t, newPath)
	if got := readFile(t, legacyPath); got != legacyWithCreds {
		t.Fatalf("legacy file must stay untouched: %q", got)
	}
}

// TestMigrateLegacyStateSkipsWhenNewHasCreds：新库已有 app 凭证 → 不动，
// 绝不让旧库覆盖 board 自己的状态。
func TestMigrateLegacyStateSkipsWhenNewHasCreds(t *testing.T) {
	dir := t.TempDir()
	legacyPath := writeSynthetic(t, dir, "sdk_state.json", legacyWithCreds)
	newPath := writeSynthetic(t, dir, "credentials.json", validBackup)

	migrated, err := MigrateLegacyState(newPath, legacyPath, "default")
	if err != nil {
		t.Fatal(err)
	}
	if migrated {
		t.Fatal("must not migrate when new store already has credentials")
	}
	if got := readFile(t, newPath); got != validBackup {
		t.Fatalf("new store was overwritten: %q", got)
	}
}

// TestMigrateLegacyStateSkipsWithoutLegacyCredentials：旧库缺失、无 app
// 凭证或 profile 对不上 → 不迁移、不凭空创建新库。
func TestMigrateLegacyStateSkipsWithoutLegacyCredentials(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		legacy  string
		profile string
	}{
		{"missing legacy", "", "default"},
		{"no app creds", `{"profiles":{"default":{}}}`, "default"},
		{"other profile", legacyWithCreds, "work"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caseDir := filepath.Join(dir, tc.name)
			if err := os.MkdirAll(caseDir, 0o700); err != nil {
				t.Fatal(err)
			}
			newPath := filepath.Join(caseDir, "credentials.json")
			var legacyPath string
			if tc.legacy != "" {
				legacyPath = writeSynthetic(t, caseDir, "sdk_state.json", tc.legacy)
			}
			migrated, err := MigrateLegacyState(newPath, legacyPath, tc.profile)
			if err != nil {
				t.Fatal(err)
			}
			if migrated {
				t.Fatalf("%s: must not migrate", tc.name)
			}
			if _, err := os.Stat(newPath); !os.IsNotExist(err) {
				t.Fatalf("%s: must not create new store", tc.name)
			}
		})
	}
}

// TestMigrateLegacyStateSkipsWhenSamePath：用户显式把 state_path 指回旧库时
// 不自我复制（同路径迁移等于无操作，写回还可能截断原文件）。
func TestMigrateLegacyStateSkipsWhenSamePath(t *testing.T) {
	dir := t.TempDir()
	same := writeSynthetic(t, dir, "sdk_state.json", legacyWithCreds)
	migrated, err := MigrateLegacyState(same, same, "default")
	if err != nil {
		t.Fatal(err)
	}
	if migrated {
		t.Fatal("same path must be a no-op")
	}
}
