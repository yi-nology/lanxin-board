package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAcquireLockExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daemon.lock")
	l1, err := AcquireLock(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l1.Release()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("lock perm=%v, want 0600", st.Mode().Perm())
	}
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

func TestEnsureTokenTrimsAndRepairsPerm(t *testing.T) {
	p := filepath.Join(t.TempDir(), "board-token")
	if err := os.WriteFile(p, []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 显式 chmod 排除 umask 干扰，确保起点确实是 0644。
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	tok, err := EnsureToken(p)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "abc" {
		t.Fatalf("token=%q, want %q（尾随换行必须被去掉）", tok, "abc")
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%v, want 0600（既有 token 文件也必须收紧）", st.Mode().Perm())
	}
}

func TestEnsureTokenRewritesEmptyFilePrivate(t *testing.T) {
	// 空文件与「仅空白」都必须重新生成：空 token 会让 k= 的空值比较通过。
	for _, content := range []string{"", "\n", "  \t\n"} {
		p := filepath.Join(t.TempDir(), "board-token")
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
		tok, err := EnsureToken(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(tok) != 64 {
			t.Fatalf("content %q: token len=%d", content, len(tok))
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			// os.WriteFile 不会 chmod 已存在文件；这里钉住重写路径的显式 chmod。
			t.Fatalf("content %q: perm=%v, want 0600", content, st.Mode().Perm())
		}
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

func TestReadLockPIDRejectsNonPositive(t *testing.T) {
	for _, content := range []string{"0\n", "-7\n", "not-a-pid\n", ""} {
		p := filepath.Join(t.TempDir(), "daemon.lock")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		// pid<=0 绝不能交给 processAlive 探测：syscall.Kill(0,...) 会向整个
		// 进程组发信号。
		if pid, err := readLockPID(p); err == nil {
			t.Fatalf("content %q 必须被拒绝，得到 pid=%d", content, pid)
		}
	}
}

func TestBindListenerReportsOccupiedPort(t *testing.T) {
	occ, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := occ.Addr().String()

	_, err = bindListener(addr)
	if err == nil {
		t.Fatal("占用中的端口必须绑定失败")
	}
	if !strings.Contains(err.Error(), "server.listen") || !strings.Contains(err.Error(), addr) {
		t.Fatalf("错误应指明 server.listen 与地址: %v", err)
	}

	if err := occ.Close(); err != nil {
		t.Fatal(err)
	}
	ln, err := bindListener(addr)
	if err != nil {
		t.Fatalf("端口释放后应可绑定: %v", err)
	}
	defer ln.Close()

	// 返回的监听器必须真的可用（能建立 TCP 连接），而不只是占位。
	c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("监听器不可连接: %v", err)
	}
	_ = c.Close()
}

func TestBindListenerRejectsInvalidAddress(t *testing.T) {
	if _, err := bindListener("not-a-valid-address"); err == nil {
		t.Fatal("非法地址必须返回错误")
	} else if !strings.Contains(err.Error(), "server.listen") {
		t.Fatalf("错误应提示 server.listen: %v", err)
	}
}

func TestValidateStoreDSN(t *testing.T) {
	if err := validateStoreDSN("/tmp/lanxin-board/data/board.db"); err != nil {
		t.Fatalf("绝对路径应通过: %v", err)
	}
	for _, dsn := range []string{
		"data/board.db",
		"board.db",
		"/tmp/board.db?x=1",
		"file:/tmp/board.db?_pragma=busy_timeout(5000)",
		"",
	} {
		err := validateStoreDSN(dsn)
		if err == nil {
			t.Fatalf("DSN %q 必须被拒绝", dsn)
		}
		if !strings.Contains(err.Error(), "store.dsn") {
			t.Fatalf("DSN %q 的错误应提示 store.dsn: %v", dsn, err)
		}
	}
}
