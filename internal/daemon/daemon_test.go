package daemon

import (
	"os"
	"path/filepath"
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