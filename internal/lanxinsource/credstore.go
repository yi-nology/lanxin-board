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
)

const (
	// defaultCredentialProfile 与 SDK 的空 profile 归一化保持一致。
	defaultCredentialProfile = "default"
	// credentialFileMode 凭证库/备份的权限：仅属主可读写。
	credentialFileMode = 0o600
)

// StatePath 计算 SDK 凭证库路径。configured 非空时原样返回（appconf 已展开
// ~，此处不得重复展开）；为空时与 SDK 默认值一致：~/.lansenger/sdk_state.json。
func StatePath(configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录: %w", err)
	}
	return filepath.Join(home, ".lansenger", "sdk_state.json"), nil
}

// EnsureCredentialBackup 在 app 凭证缺失时从备份恢复，返回是否执行了恢复。
//
// 行为（与 spec §10 一一对应）：
//   - state 可解析且当前 profile 的 app_id/app_secret 均非空 → 不动作；
//   - 备份缺失/不可解析/profile 缺少 app 凭证 → 不报错、不动作（让正常的
//     SDK 初始化报告真正的问题；绝不用坏状态覆盖好备份）；
//   - state 缺失/不可解析 → 用备份原始字节整文件恢复（原子写 0600）；
//   - state 可解析但 app 凭证缺失 → 只合并 app_id/app_secret 及备份中非空的
//     api_gateway_url/passport_url/redirect_uri/encoding_key，保留当前 profile
//     的其余字段（user/refresh token、到期时间、staff_id、user_tokens、
//     callback_token 等）与 active_profile、其他 profile。
func EnsureCredentialBackup(statePath, backupPath, profile string) (bool, error) {
	if profile == "" {
		profile = defaultCredentialProfile
	}

	stateRoot, stateOK := readJSONObject(statePath)
	if stateOK {
		if p, ok := profileObject(stateRoot, profile); ok && hasAppCredentials(p) {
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
		if err := writeFileAtomic(statePath, backupBytes, credentialFileMode); err != nil {
			return false, fmt.Errorf("恢复凭证库 %s 失败: %w", statePath, err)
		}
		return true, nil
	}

	// state 可解析但 app 凭证缺失：合并，不整文件替换。
	merged, ok := mergeAppCredentials(stateRoot, backupProfile, profile)
	if !ok {
		// 结构异常（profiles 不是对象等）：按不可恢复处理，不冒写坏风险。
		return false, nil
	}
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return false, fmt.Errorf("编码凭证库 %s 失败: %w", statePath, err)
	}
	if err := writeFileAtomic(statePath, data, credentialFileMode); err != nil {
		return false, fmt.Errorf("合并恢复凭证库 %s 失败: %w", statePath, err)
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
	if err := writeFileAtomic(backupPath, b, credentialFileMode); err != nil {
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

// mergeAppCredentials 在 stateRoot 上就地合并 backupProfile 的 app 凭证与
// 非空端点/编码字段。返回 ok=false 表示 state 结构无法安全合并。
func mergeAppCredentials(stateRoot, backupProfile map[string]any, profile string) (map[string]any, bool) {
	profiles, ok := stateRoot["profiles"].(map[string]any)
	if !ok {
		if stateRoot["profiles"] != nil {
			return nil, false
		}
		profiles = map[string]any{}
		stateRoot["profiles"] = profiles
	}
	p, ok := profiles[profile].(map[string]any)
	if !ok {
		if profiles[profile] != nil {
			return nil, false
		}
		p = map[string]any{}
		profiles[profile] = p
	}
	p["app_id"] = backupProfile["app_id"]
	p["app_secret"] = backupProfile["app_secret"]
	// 端点/编码只有当前为空且备份有非空值时才补，避免覆盖用户手动配置。
	for _, k := range []string{"api_gateway_url", "passport_url", "redirect_uri", "encoding_key"} {
		if nonEmptyString(p[k]) {
			continue
		}
		if nonEmptyString(backupProfile[k]) {
			p[k] = backupProfile[k]
		}
	}
	return stateRoot, true
}

// writeFileAtomic 在同一目录创建临时文件 → 写 → Sync → Close → Chmod →
// Rename，保证目标文件不会出现「截断后未写完」的中间态。失败时清理临时文件。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".credential-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件失败（目标 %s）: %w", path, err)
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("写入临时文件失败（目标 %s）: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("同步临时文件失败（目标 %s）: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("关闭临时文件失败（目标 %s）: %w", path, err)
	}
	if err := os.Chmod(tmp, perm); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("设置文件权限失败（目标 %s）: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("替换目标文件失败（目标 %s）: %w", path, err)
	}
	return nil
}
