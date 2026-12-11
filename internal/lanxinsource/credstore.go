package lanxinsource

// 凭证备份与恢复：SDK 写 sdk_state.json 不是原子写（先截断再写），进程在
// 写入中途退出会留下空/半截文件，导致 app 凭证丢失；同时 lansenger CLI 的
// 「重新授权」流程也可能以空状态覆盖。按 spec §10：每次成功读取后备份原文
// 到 ~/.lanxin-board/credential-backup.json（0600），启动时缺失即恢复。
//
// 所有函数都不打印文件内容；错误只带路径，绝不带 secret/token。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"lanxin-board/internal/fsutil"
)

const (
	// defaultCredentialProfile 与 SDK 的空 profile 归一化保持一致。
	defaultCredentialProfile = "default"
	// credentialFileMode 凭证库/备份的权限：仅属主可读写。
	credentialFileMode = 0o600
)

// StatePath 计算 SDK 凭证库路径。configured 非空时原样返回（appconf 已展开
// ~，此处不得重复展开）；为空时默认 board 自有凭证库：~/.lanxin-board/credentials.json
// （不再依赖 lansenger CLI 的 ~/.lansenger/sdk_state.json）。
func StatePath(configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录: %w", err)
	}
	return filepath.Join(home, ".lanxin-board", "credentials.json"), nil
}

// EnsureCredentialBackup 在 app 凭证缺失时从备份恢复，返回是否执行了恢复。
//
// 行为（与 spec §10 一一对应）：
//   - state 可解析且当前 profile 的 app_id/app_secret 均非空 → 不动作；
//   - 备份缺失/不可解析/profile 缺少 app 凭证 → 不报错、不动作（让正常的
//     SDK 初始化报告真正的问题；绝不用坏状态覆盖好备份）；
//   - state 缺失/不可解析 → 用备份原始字节整文件恢复（原子写 0600）；
//   - state 可解析且 app 凭证齐全、用户 token 已有素材 → 不动作；
//   - state 可解析但存在缺口 → 合并恢复（不整文件替换）：app 凭证成对补齐，
//     api_gateway_url/passport_url/redirect_uri/encoding_key 只在当前缺失/
//     为空时从备份补齐；当前非空值（含当前 profile 的其余字段、
//     active_profile、其他 profile）绝不覆盖；
//   - 用户 token 以「整套」为单位恢复：当前 profile 已有任一 token 素材
//     （flat user_token/refresh_token 或非空 user_tokens）时完全不从备份
//     补 token 字段；当前完全没有 token 时才整套恢复备份（优先 nested
//     user_tokens，否则 flat 字段）。
func EnsureCredentialBackup(statePath, backupPath, profile string) (bool, error) {
	if profile == "" {
		profile = defaultCredentialProfile
	}

	stateRoot, stateOK := readJSONObject(statePath)
	if stateOK {
		// 快速路径：app 凭证与用户 token 字段都齐全，无需读备份。缺任何一类
		// 都继续走合并（例如 app 凭证在、token 被授权流程覆盖丢失）。
		if p, ok := profileObject(stateRoot, profile); ok && hasAppCredentials(p) && !hasMissingUserFields(p) {
			return false, nil
		}
	}

	// 读取备份原始字节：整文件恢复要求逐字节一致，且只解析一次。
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		return false, nil
	}
	var backupRoot map[string]any
	if err := json.Unmarshal(backupBytes, &backupRoot); err != nil || backupRoot == nil {
		return false, nil
	}
	backupProfile, ok := profileObject(backupRoot, profile)
	if !ok || !hasAppCredentials(backupProfile) {
		return false, nil
	}

	// state 缺失/不可解析：整文件恢复备份原文。
	if !stateOK {
		if err := fsutil.WriteFileAtomic(statePath, backupBytes, credentialFileMode); err != nil {
			return false, fmt.Errorf("恢复凭证库 %s 失败: %w", statePath, err)
		}
		return true, nil
	}

	// state 可解析但存在缺口：合并，不整文件替换。
	merged, changed, ok := mergeFromBackup(stateRoot, backupProfile, profile)
	if !ok {
		// 结构异常（profiles 不是对象等）：按不可恢复处理，不冒写坏风险。
		return false, nil
	}
	if !changed {
		// 备份没有可补的值（例如备份也不含 token）：不写盘、不报「已恢复」。
		return false, nil
	}
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return false, fmt.Errorf("编码凭证库 %s 失败: %w", statePath, err)
	}
	if err := fsutil.WriteFileAtomic(statePath, data, credentialFileMode); err != nil {
		return false, fmt.Errorf("合并恢复凭证库 %s 失败: %w", statePath, err)
	}
	return true, nil
}

// LegacyStatePath 返回 lansenger CLI 共享凭证库的默认路径
// （~/.lansenger/sdk_state.json）。仅用于一次性迁移与文档说明。
func LegacyStatePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录: %w", err)
	}
	return filepath.Join(home, ".lansenger", "sdk_state.json"), nil
}

// MigrateLegacyState 把 lansenger CLI 共享凭证库一次性迁移到 board 自有凭证库。
//
// 行为（保守优先）：
//   - statePath == legacyPath（用户显式指回旧库）→ no-op；
//   - 新库可解析且指定 profile 已有完整 app 凭证 → no-op（board 自有状态权威，
//     绝不让旧库覆盖 board 自己的授权状态）；
//   - 旧库缺失、不可解析或指定 profile 没有 app 凭证 → no-op（不凭空建库，
//     让正常的 New 报真正的问题）；
//   - 其余情况（新库缺失/损坏且旧库可用）→ 整文件复制（含用户 token，授权
//     不丢），0600；旧库原样保留，lansenger CLI 不受影响。
//
// 返回是否执行了迁移。绝不打印文件内容。
func MigrateLegacyState(statePath, legacyPath, profile string) (bool, error) {
	if statePath == "" || legacyPath == "" || statePath == legacyPath {
		return false, nil
	}
	if root, ok := readJSONObject(statePath); ok {
		if p, ok := profileObject(root, profile); ok && hasAppCredentials(p) {
			return false, nil
		}
	}
	root, ok := readJSONObject(legacyPath)
	if !ok {
		return false, nil
	}
	p, ok := profileObject(root, profile)
	if !ok || !hasAppCredentials(p) {
		return false, nil
	}
	b, err := os.ReadFile(legacyPath)
	if err != nil {
		return false, fmt.Errorf("读取旧凭证库 %s 失败: %w", legacyPath, err)
	}
	if err := fsutil.WriteFileAtomic(statePath, b, credentialFileMode); err != nil {
		return false, fmt.Errorf("写入凭证库 %s 失败: %w", statePath, err)
	}
	return true, nil
}

// BackupCredentials 把当前凭证库原文备份到 backupPath（0600）。state 缺失/
// 不可解析、或没有任何 profile 同时具备 app_id/app_secret 时不动作：坏状态
// 永远不能覆盖已有好备份。
func BackupCredentials(statePath, backupPath string) error {
	b, err := os.ReadFile(statePath)
	if err != nil {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil || root == nil {
		return nil
	}
	if !anyProfileHasAppCredentials(root) {
		return nil
	}
	if err := fsutil.WriteFileAtomic(backupPath, b, credentialFileMode); err != nil {
		return fmt.Errorf("写入凭证备份 %s 失败: %w", backupPath, err)
	}
	return nil
}

// readJSONObject 读取并解析 JSON 对象。文件缺失、读取失败或内容不是 JSON
// 对象时返回 ok=false（调用方按「不可用」处理，不区分具体原因，避免把读取
// 错误当成需要恢复的信号）。
func readJSONObject(path string) (map[string]any, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// profileObject 从 {"profiles":{...}} 结构中取出指定 profile 对象。
func profileObject(root map[string]any, profile string) (map[string]any, bool) {
	profiles, ok := root["profiles"].(map[string]any)
	if !ok {
		return nil, false
	}
	p, ok := profiles[profile].(map[string]any)
	if !ok {
		return nil, false
	}
	return p, true
}

// hasAppCredentials 判断 profile 是否具备完整的 app 凭证。
func hasAppCredentials(p map[string]any) bool {
	if p == nil {
		return false
	}
	return nonEmptyString(p["app_id"]) && nonEmptyString(p["app_secret"])
}

func nonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

// anyProfileHasAppCredentials 判断是否存在任一具备完整 app 凭证的 profile。
func anyProfileHasAppCredentials(root map[string]any) bool {
	profiles, ok := root["profiles"].(map[string]any)
	if !ok {
		return false
	}
	for _, v := range profiles {
		if p, ok := v.(map[string]any); ok && hasAppCredentials(p) {
			return true
		}
	}
	return false
}

// flatTokenFields 是 flat 形式的用户 token 字段（SDK 的 legacy 布局）。
// 恢复时整组一起补，不逐字段拼装，避免 flat/nested 混合。
var flatTokenFields = []string{
	"user_token", "refresh_token", "staff_id",
	"user_token_expiry", "refresh_token_expiry",
}

// hasAnyTokenMaterial 判断 profile 是否已有任何用户 token 素材：非空
// user_tokens 对象、非空 flat user_token 或非空 refresh_token 均算。
//
// SDK 的 LoadUserToken("") 在 flat user_token+staff_id 非空时优先取 flat，
// 即使 nested user_tokens 更新；因此合并恢复必须按「整套 token」判断，
// 不能逐字段补齐（那会拼出 stale flat + fresh nested 的混合集合）。
func hasAnyTokenMaterial(p map[string]any) bool {
	if p == nil {
		return false
	}
	if tokens, ok := p["user_tokens"].(map[string]any); ok && len(tokens) > 0 {
		return true
	}
	return nonEmptyString(p["user_token"]) || nonEmptyString(p["refresh_token"])
}

// hasMissingUserFields 判断 profile 是否完全没有任何用户 token 素材，即
// 可由备份整套恢复。只有「一点 token 都没有」才算缺口；已有部分 token
// 的 profile 不会从备份补任何 token 字段（见 mergeFromBackup）。
func hasMissingUserFields(p map[string]any) bool {
	return !hasAnyTokenMaterial(p)
}

// isMissingValue 判断凭证字段是否「缺失/为空」：nil、空串、空对象/数组、
// 零值数字都算缺口；非空串、非零数字、布尔值、非空容器视为已有值。
// user_tokens 是对象、expiry 是数字，不能只按字符串判断。
func isMissingValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case float64:
		return x == 0
	case json.Number:
		return x.String() == "" || x.String() == "0"
	case bool:
		return false
	case map[string]any:
		return len(x) == 0
	case []any:
		return len(x) == 0
	default:
		return false
	}
}

// mergeFromBackup 在 stateRoot 上就地合并 backupProfile：app 凭证成对补齐、
// 端点/编码仅在当前缺失时补；用户 token 按整套恢复（当前已有任一 token
// 素材时不补任何 token 字段）。changed 表示是否真的补了值（没有可补项时
// 不写盘）。返回 ok=false 表示 state 结构无法安全合并。
func mergeFromBackup(stateRoot, backupProfile map[string]any, profile string) (map[string]any, bool, bool) {
	profiles, ok := stateRoot["profiles"].(map[string]any)
	if !ok {
		if stateRoot["profiles"] != nil {
			return nil, false, false
		}
		profiles = map[string]any{}
		stateRoot["profiles"] = profiles
	}
	p, ok := profiles[profile].(map[string]any)
	if !ok {
		if profiles[profile] != nil {
			return nil, false, false
		}
		p = map[string]any{}
		profiles[profile] = p
	}
	changed := false
	// app_id/app_secret 是一对：任一缺失时整体取备份值（保持原有合并语义）。
	if !hasAppCredentials(p) {
		p["app_id"] = backupProfile["app_id"]
		p["app_secret"] = backupProfile["app_secret"]
		changed = true
	}
	// 端点/编码只有当前为空且备份有非空值时才补，避免覆盖用户手动配置。
	for _, k := range []string{"api_gateway_url", "passport_url", "redirect_uri", "encoding_key"} {
		if nonEmptyString(p[k]) {
			continue
		}
		if nonEmptyString(backupProfile[k]) {
			p[k] = backupProfile[k]
			changed = true
		}
	}
	// 用户 token 以「整套」为单位恢复：
	//   - 当前已有任一 token 素材 → 不从备份补任何 token 字段（备份可能
	//     是更旧的授权状态；混合集合会让 SDK 优先 stale flat 值）；
	//   - 当前完全没有 token 素材 → 备份有非空 nested user_tokens 时只恢复
	//     nested（flat 字段保持缺失/为空，SDK 才会用 nested）；否则备份有
	//     非空 flat user_token 时恢复整套 flat 字段。
	if !hasAnyTokenMaterial(p) {
		if tokens, ok := backupProfile["user_tokens"].(map[string]any); ok && len(tokens) > 0 {
			p["user_tokens"] = backupProfile["user_tokens"]
			changed = true
		} else if nonEmptyString(backupProfile["user_token"]) {
			for _, k := range flatTokenFields {
				if isMissingValue(backupProfile[k]) {
					continue
				}
				p[k] = backupProfile[k]
				changed = true
			}
		}
	}
	return stateRoot, changed, true
}
