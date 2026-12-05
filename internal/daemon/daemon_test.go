package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAcquireLockExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daemon.lock")
	l1, err := AcquireLock(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l1.Release()
	if _, err := AcquireLock(p); err == nil {
		t.Fatal("second lock must fail")
	}
}

func TestEnsureTokenPersistsAndIsPrivate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "board-token")
	tok1, err := EnsureToken(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok1) != 64 {
		t.Fatalf("token len=%d", len(tok1))
	}
	tok2, err := EnsureToken(p)
	if err != nil {
		t.Fatal(err)
	}
	if tok1 != tok2 {
		t.Fatal("token must be stable across restarts")
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%v", st.Mode().Perm())
	}
}

func TestConfigDirPrivate(t *testing.T) {
	dir := t.TempDir()
	if err := ensureDir(filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, "data"))
	// 断言数值权限位：FileMode.Perm().String() 渲染为 "-rwx------"，永不
	// 含 "700" 数字后缀（brief 原断言不可通过），此处按同一意图比较数值。
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("perm=%v", st.Mode().Perm())
	}
}

func TestAcquireLockReclaimsStalePID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daemon.lock")
	if err := os.WriteFile(p, []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := AcquireLock(p)
	if err != nil {
		t.Fatalf("陈旧锁应被回收: %v", err)
	}
	defer l.Release()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(b)), strconv.Itoa(os.Getpid()); got != want {
		t.Fatalf("锁文件 pid=%q, want %q", got, want)
	}
}

func TestAcquireLockRejectsLivePID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daemon.lock")
	if err := os.WriteFile(p, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(p); err == nil {
		t.Fatal("存活进程持有的锁必须拒绝")
	} else if !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
		t.Fatalf("错误信息应包含存活 pid: %v", err)
	}
}

func TestAcquireLockUnparseablePIDKeepsError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daemon.lock")
	if err := os.WriteFile(p, []byte("not-a-pid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(p); err == nil {
		t.Fatal("pid 不可解析时必须保持加锁失败")
	}
}

func TestReleaseKeepsForeignLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daemon.lock")
	l, err := AcquireLock(p)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟锁在持有期间被另一个进程替换（pid 非本进程）。
	if err := os.WriteFile(p, []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.Release()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("Release 不得删除他人的锁: %v", err)
	}
}