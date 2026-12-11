// Package fsutil 收敛本仓的手写原子文件 IO：临时文件、原子替换、原子写。
// 此前 appconf / service / lanxinsource 三处各自手写 CreateTemp → Write →
// Sync → Chmod → Rename，失败清理语义漂移；本包是唯一实现。
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// WriteTemp 在 dir 下创建并写入一个临时文件（写 → Sync → Chmod）。
// 返回「路径 + 幂等清理函数」，defer cleanup() 即可；清理只删临时文件，
// 不影响已经 rename 到目标位置的文件。
func WriteTemp(dir, pattern string, data []byte, perm os.FileMode) (string, func(), error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", nil, fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmp := f.Name()
	var once sync.Once
	cleanup := func() {
		once.Do(func() { _ = os.Remove(tmp) })
	}
	fail := func(err error) (string, func(), error) {
		_ = f.Close()
		cleanup()
		return "", nil, fmt.Errorf("写入临时文件失败: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Chmod(tmp, perm); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("设置临时文件权限失败: %w", err)
	}
	return tmp, cleanup, nil
}

// RenameReplace 用 tmp 原子替换 path（rename(2)；tmp 必须与 path 同目录，
// WriteTemp 的产物满足）。失败时不清理 tmp，由调用方的 cleanup 兜底。
func RenameReplace(tmp, path string) error {
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("替换目标文件失败: %w", err)
	}
	return nil
}

// WriteFileAtomic 原子写文件：WriteTemp + RenameReplace。目标文件不会出现
// 「截断后未写完」的中间态；失败时清理临时文件。
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	pattern := "." + filepath.Base(path) + ".tmp-*"
	tmp, cleanup, err := WriteTemp(dir, pattern, data, perm)
	if err != nil {
		return err
	}
	if err := RenameReplace(tmp, path); err != nil {
		cleanup()
		return fmt.Errorf("替换 %s 失败: %w", path, err)
	}
	return nil
}
