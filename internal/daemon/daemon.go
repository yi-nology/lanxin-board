// Package daemon 装配常驻进程：bootstrap + hertz + loop + cron + 凭证/token/锁。
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	hlog "github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/oekit/authx/uidgen"
	"github.com/oekit/bootstrap"
	async "github.com/oekit/concurrency/async"
	"github.com/oekit/concurrency/loop"
	"github.com/oekit/gormx"
	ohertz "github.com/oekit/hertz"
	"github.com/oekit/hertz/health"
	"github.com/oekit/logx"
	mw "github.com/oekit/middleware"
	tlocal "github.com/oekit/timertask/local"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/fsutil"
	"lanxin-board/internal/httpapi"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/service"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

// sqlRedactColumns 是 SQL 日志列级脱敏清单：消息正文（text/snippet/title/
// content）+ 会话名/发送者/会话 ID（chat_name/sender/chat_id）。隐私测试引用
// 同一份清单，防止 daemon 与测试的脱敏列漂移。
var sqlRedactColumns = []string{
	"text", "snippet", "title", "content", "chat_name", "sender", "chat_id",
}

// Lock 是 daemon 的单实例 pid 锁；用 AcquireLock 获取、Release 释放。
type Lock struct{ path string }

// AcquireLock 以 O_EXCL 创建 pid 锁文件：同时只允许一个 daemon 实例。
// 非干净退出（SIGKILL/崩溃/重启）留下的陈旧锁会被回收：锁文件里的 pid
// 已不存在时删除并重试 O_EXCL 恰好一次；pid 可解析且进程存活（含 EPERM，
// 无权发信号也视为存活）或 pid 不可解析时保持「已有 daemon 在运行」错误。
func AcquireLock(path string) (*Lock, error) {
	l, err := createLock(path)
	if err == nil {
		return l, nil
	}
	if !os.IsExist(err) {
		return nil, err
	}
	pid, perr := readLockPID(path)
	if perr != nil {
		return nil, fmt.Errorf("已有 daemon 在运行（锁文件 %s）", path)
	}
	if processAlive(pid) {
		return nil, fmt.Errorf("已有 daemon 在运行（锁文件 %s，pid=%d）", path, pid)
	}
	// 删除前重读一遍，缩小「读 pid → remove」之间被新持有者替换的窗口；
	// 内容已变化时不再删除别人的新锁。
	if cur, rerr := readLockPID(path); rerr != nil || cur != pid {
		return nil, fmt.Errorf("已有 daemon 在运行（锁文件 %s）", path)
	}
	if rmErr := os.Remove(path); rmErr != nil && !os.IsNotExist(rmErr) {
		return nil, fmt.Errorf("清理陈旧锁 %s 失败: %w", path, rmErr)
	}
	l, err = createLock(path)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("已有 daemon 在运行（锁文件 %s）", path)
		}
		return nil, err
	}
	return l, nil
}

// createLock 执行一次 O_EXCL 创建并写入当前 pid。
func createLock(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, werr := fmt.Fprintf(f, "%d\n", os.Getpid())
	cerr := f.Close()
	if werr != nil || cerr != nil {
		// 写/关失败会留下不可解析的半截锁文件（永久阻塞后续启动），
		// best-effort 删除后再返回错误。
		_ = os.Remove(path)
		if werr != nil {
			return nil, werr
		}
		return nil, cerr
	}
	return &Lock{path: path}, nil
}

// readLockPID 读取锁文件中的 pid；缺失、非数字或 <=0 均视为不可解析
// （<=0 尤其危险：syscall.Kill(0, ...) 会向整个进程组发信号）。
func readLockPID(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("锁文件 %s 中的 pid 非法", path)
	}
	return pid, nil
}

// processAlive 用 signal 0 探测进程是否存在。EPERM（进程存在但无权发信号）
// 视为存活；ESRCH/os.ErrProcessDone 视为已退出；其他错误保守视为存活。
func processAlive(pid int) bool {
	if pid <= 0 {
		return true
	}
	err := syscall.Kill(pid, 0)
	switch {
	case err == nil:
		return true
	case errors.Is(err, syscall.EPERM):
		return true
	case errors.Is(err, syscall.ESRCH), errors.Is(err, os.ErrProcessDone):
		return false
	default:
		return true
	}
}

// Release 仅在锁文件仍属于本进程（pid == os.Getpid()）时删除，避免陈旧锁
// 回收竞态下删掉另一个进程刚建立的新锁。
func (l *Lock) Release() {
	if l == nil {
		return
	}
	pid, err := readLockPID(l.path)
	if err != nil || pid != os.Getpid() {
		return
	}
	_ = os.Remove(l.path)
}

// EnsureToken 读取 board-token；缺失/为空时生成 32 字节随机 hex 并落盘。
// 已存在的 token 保持稳定（重启后同一看板 URL 仍然有效）；返回前 TrimSpace，
// 手工编辑留下的尾随换行不会破坏 URL 中的 token 匹配。两条路径都强制 0600：
// os.WriteFile 只对新建文件应用 perm，已存在的文件必须显式 chmod。
func EnsureToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		// 只含空白的内容等同空文件：返回空 token 会让 k= 的空值比较通过，
		// 必须走重新生成路径。
		if tok := strings.TrimSpace(string(b)); tok != "" {
			if cerr := os.Chmod(path, 0o600); cerr != nil {
				return "", cerr
			}
			return tok, nil
		}
	}
	tok, err := uidgen.RandomHexE(32)
	if err != nil {
		return "", err
	}
	// 原子写（fsutil）：避免 daemon 崩溃留下截断的 token 文件。
	if err := fsutil.WriteFileAtomic(path, []byte(tok), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// validateStoreDSN 校验 store.dsn 是绝对路径且不含查询参数。daemon 以
// Dir(Dir(DSN)) 放 board-token、Dir(DSN) 放 daemon.lock/audit.jsonl；相对
// 路径会让这些文件悄悄落到 CWD，带 ? 的 DSN 还会破坏 sqlite 文件路径语义。
func validateStoreDSN(dsn string) error {
	if dsn == "" {
		return fmt.Errorf("store.dsn 不能为空")
	}
	if strings.Contains(dsn, "?") {
		return fmt.Errorf("store.dsn 不支持查询参数（%q），请使用纯文件路径", dsn)
	}
	if !filepath.IsAbs(dsn) {
		return fmt.Errorf("store.dsn 必须是绝对路径（当前 %q）", dsn)
	}
	return nil
}

// bindListener 在启动 HTTP 服务前显式绑定监听地址。oekit/hertz 把监听失败
// （如端口被占用）转成 app.RequestShutdown（取消 ctx），bootstrap.Run 仍返回
// nil ⇒ CLI 以 0 退出，启动失败会被误报为成功；先 net.Listen 才能给出可操作
// 的错误和真实端口。
func bindListener(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("无法监听 %s（端口可能被占用，请修改 server.listen）: %w", addr, err)
	}
	return ln, nil
}

// ensureDir 创建目录（0700）。已存在的目录不改权限：DSN 可配置到任意路径，
// 无条件 chmod 父目录可能改动共享目录（MkdirAll 只对新建目录应用 perm）。
func ensureDir(dir string) error { return os.MkdirAll(dir, 0o700) }

// dataDirKnownFiles 是数据目录中「属于本看板」的文件/子目录集合。目录里
// 只有这些内容（或为空）时才允许自动收紧权限——DSN 可能指向共享目录，
// 含未知内容时绝不 chmod。
var dataDirKnownFiles = map[string]struct{}{
	"board-token": {}, "daemon.lock": {}, "audit.jsonl": {}, "data": {},
	"rules.yaml": {}, "credential-backup.json": {}, "mcp.json": {}, "config.yaml": {},
}

// tightenDataDirPerm 把「看起来属于本看板」的数据目录收紧到 0700：手工
// mkdir 的目录常是 0755，board-token/审计文件在其中时属于权限隐患。
// 目录非空含未知内容、或属主不是当前用户时不动（共享目录安全优先）。
func tightenDataDirPerm(dir string) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() == 0o700 {
		return
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid != uint32(os.Getuid()) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if _, ok := dataDirKnownFiles[e.Name()]; !ok {
			return
		}
	}
	if err := os.Chmod(dir, 0o700); err == nil {
		logx.WithService("daemon").Info("已收紧数据目录权限为 0700", "dir", dir)
	}
}

// Run 启动常驻进程：ctx 用于启动阶段的初始化调用；启动成功后阻塞到
// bootstrap 收到 SIGINT/SIGTERM（优雅关停）或启动失败。
func Run(ctx context.Context, cfg *appconf.Config, version string, stdout io.Writer) error {
	logx.UseSlog("lanxin-board")
	// oekit/concurrency/async 的后台 goroutine panic 缺省走标准库 log；统一接到
	// 结构化日志（GoSafe 已 recover，这里只决定汇出口，不改变恢复语义）。
	async.SetPanicHandler(func(pctx context.Context, r any, stack []byte) {
		logx.WithService("async").Error("后台任务 panic", logx.ErrKey, fmt.Sprintf("%v", r), "stack", string(stack))
	})
	if err := validateStoreDSN(cfg.Store.DSN); err != nil {
		return err
	}
	baseDir := filepath.Dir(cfg.Store.DSN)
	tokenDir := filepath.Dir(baseDir)
	if err := ensureDir(baseDir); err != nil {
		return err
	}
	if err := ensureDir(tokenDir); err != nil {
		return err
	}
	// board-token 所在目录（DSN 上两级）与数据目录都收紧：前者直接决定
	// 看板访问权，后者存审计/锁文件。
	tightenDataDirPerm(tokenDir)
	tightenDataDirPerm(baseDir)
	lock, err := AcquireLock(filepath.Join(baseDir, "daemon.lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	token, err := EnsureToken(appconf.BoardTokenPath(cfg.Store.DSN))
	if err != nil {
		return err
	}

	// Carried-forward Task 4 privacy: gormx 默认 Info logger 打印完整绑定值，
	// 消息正文与会话元信息必须列级脱敏后才能开日志（见 sqlRedactColumns）。
	// SQLite 单机：并发上限对齐同步并发 + 少量余量，避免测试/高负载时
	// 「connection pool 未设置上限」告警与无界连接。
	st, err := store.OpenWithOptions(cfg.Store.DSN,
		gormx.WithLogger(
			gormx.NewDefaultLogger(gormx.WithRedactColumns(sqlRedactColumns...)),
		),
		gormx.WithConnectionPool(cfg.Sync.Concurrency+2, 2, time.Hour),
	)
	if err != nil {
		return fmt.Errorf("打开数据库失败（若文件损坏，删除 %s 后重启）: %w", cfg.Store.DSN, err)
	}
	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("数据库迁移失败（若文件损坏，删除 %s 后重建）: %w", cfg.Store.DSN, err)
	}
	// 凭证库不是原子写：SDK/CLI 中途退出可能留下空文件。启动时若 app 凭证
	// 缺失则从 0600 备份恢复；恢复失败只告警，让后续 SDK 初始化报告真正原因。
	statePath, err := lanxinsource.StatePath(cfg.Lanxin.StatePath)
	if err != nil {
		return fmt.Errorf("确定蓝信凭证库路径失败: %w", err)
	}
	backupPath := filepath.Join(tokenDir, "credential-backup.json")
	restored, err := lanxinsource.EnsureCredentialBackup(statePath, backupPath, cfg.Lanxin.Profile)
	if err != nil {
		logx.WithService("daemon").Warn("凭证备份恢复失败", logx.ErrKey, err)
	} else if restored {
		logx.WithService("daemon").Warn("凭证缺失，已从备份恢复")
	}
	// 从 lansenger CLI 共享库（~/.lansenger/sdk_state.json）一次性迁移到 board
	// 自有凭证库；新库已有凭证时是 no-op。失败只告警，不掩盖后续初始化错误。
	legacyPath, err := lanxinsource.LegacyStatePath()
	if err != nil {
		return fmt.Errorf("确定旧版凭证库路径失败: %w", err)
	}
	migrated, err := lanxinsource.MigrateLegacyState(statePath, legacyPath, cfg.Lanxin.Profile)
	if err != nil {
		logx.WithService("daemon").Warn("旧凭证库迁移失败", logx.ErrKey, err)
	} else if migrated {
		logx.WithService("daemon").Warn("已从 ~/.lansenger/sdk_state.json 迁移凭证到 board 自有凭证库")
	}
	src, err := lanxinsource.New(cfg.Lanxin)
	if err != nil {
		return err
	}
	me, err := src.Me(ctx)
	if err != nil {
		return fmt.Errorf("读取本人身份失败（先运行 lanxin-board auth login）: %w", err)
	}
	// 成功读取（含 SDK 刷新后的 token）后备份原文；失败不影响启动。
	if err := lanxinsource.BackupCredentials(statePath, backupPath); err != nil {
		logx.WithService("daemon").Warn("凭证备份写入失败", logx.ErrKey, err)
	}
	// 待回复时效优先级：config.yaml 的 pending.max_age（非零）> rules.yaml
	// 的 max_age > 内嵌默认 72h。LoadWithMaxAge 只覆盖引擎内值，不回写规则文件。
	eng, err := rules.LoadWithMaxAge(filepath.Join(tokenDir, "rules.yaml"), me.Name, cfg.Pending.MaxAge)
	if err != nil {
		return err
	}
	hub := events.New()
	auditPath := filepath.Join(baseDir, "audit.jsonl")
	auditLog, err := audit.New(auditPath)
	if err != nil {
		return err
	}
	_ = os.Chmod(auditPath, 0o600)
	syn := syncer.New(src, st, eng, hub, cfg.Sync)
	svc := service.New(service.Deps{Store: st, Syncer: syn, Hub: hub, Audit: auditLog, Lanxin: src, Cfg: cfg, Rules: eng, RulesName: me.Name, ConfigPath: appconf.Path()})

	// 先绑定端口再打印 URL：端口冲突必须在启动阶段以可操作错误失败，而不是
	// 被 oekit/hertz 转成 RequestShutdown 后让 boot.Run 返回 nil（exit 0）。
	ln, err := bindListener(cfg.Server.Listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	// 实际监听地址可能与配置不同（如 :0 取随机端口）：URL 与 httpapi 的 Host
	// 白名单都必须用 ln.Addr()，否则打印的端口错误且 Host 校验会拒绝请求。
	effectiveListen := ln.Addr().String()

	fmt.Fprintf(stdout, "看板地址: http://%s/#k=%s\n", effectiveListen, token)

	boot, err := bootstrap.New(
		bootstrap.WithServiceName("lanxin-board"),
		bootstrap.WithShutdownTimeout(10*time.Second),
	)
	if err != nil {
		return err
	}
	return boot.Run(func(a *bootstrap.App) error {
		// Web 授权流程：Start 返回授权 URL + 本地回调，Result 统一做审计/备份。
		recordAuth := func(err error) {
			// 审计只记录动作与结果，绝不带 token/授权码。
			ev := audit.Event{Actor: "user", Action: "reauthorize", Origin: "ui",
				Result: "ok", Ts: time.Now().Format(time.RFC3339Nano)}
			if err != nil {
				ev.Result, ev.ErrCode = "error", 50201
			}
			if aerr := auditLog.Append(ev); aerr != nil {
				logx.WithService("daemon").Warn("审计写入失败", logx.ErrKey, aerr)
			}
			if err == nil {
				// 授权流程会重写凭证库；成功后立刻刷新备份（失败仅告警）。
				if berr := lanxinsource.BackupCredentials(statePath, backupPath); berr != nil {
					logx.WithService("daemon").Warn("凭证备份写入失败", logx.ErrKey, berr)
				}
			}
		}
		api := httpapi.New(svc, token, hub, version, effectiveListen, nil)
		api.SetAuthHooks(httpapi.AuthHooks{
			Start: func(ctx context.Context) (httpapi.AuthFlow, error) {
				return lanxinsource.StartLoginFlow(ctx, cfg.Lanxin)
			},
			Exchange: func(ctx context.Context, code string) error {
				return src.Exchange(ctx, code)
			},
			Result: recordAuth,
		})

		a.AddResource("store", func(context.Context) error { return st.Close(context.Background()) })
		a.AddResource("audit", func(context.Context) error { return auditLog.Close() })
		a.AddResource("sse-hub", func(context.Context) error { hub.Close(); return nil })

		// 监听器已在启动阶段绑定；WithListener 同时把 Options.Addr 设为
		// ln.Addr()，oekit/hertz 的就绪探活据此拨号。
		h := server.New(server.WithListener(ln), server.WithExitWaitTime(5*time.Second))
		hlog.SetLogger(ohertz.NewLogger(logx.NewSlogLogger("lanxin-board-http")))
		h.Use(mw.DefaultMiddleware(mw.StackConfig{SkipPaths: []string{"/api/events"}})...)
		health.RegisterHealthRoutes(h)
		api.Register(h)
		ohertz.RunServer(a, "http", h, ohertz.WithOnReady(func(context.Context) { a.Ready() }))

		loopHandle := loop.Run(a.Context(), loop.Config{
			Interval: cfg.Sync.Interval,
			Name:     "sync-tick",
		}, func(ctx context.Context) {
			if _, err := svc.Scan(ctx, 0); err != nil {
				logx.WithService("daemon").Error("tick 失败", logx.ErrKey, err)
				return
			}
			// 同步成功后 SDK 可能已刷新 token：刷新备份（失败仅告警，不影响
			// 同步结果）。
			if berr := lanxinsource.BackupCredentials(statePath, backupPath); berr != nil {
				logx.WithService("daemon").Warn("凭证备份写入失败", logx.ErrKey, berr)
			}
		})
		a.AddResource("sync-loop", func(context.Context) error { loopHandle.Wait(); return nil })

		sched, err := tlocal.New(tlocal.Config{Concurrency: 1})
		if err != nil {
			return err
		}
		if err := sched.Schedule("30 3 * * *", func(ctx context.Context, at time.Time) error {
			logx.WithService("daemon").Info("每日清理", "at", at.Format(time.RFC3339))
			return svc.Prune(ctx)
		}); err != nil {
			return err
		}
		a.GoBackground("cron", func(ctx context.Context) { _ = sched.Start(ctx) })
		a.AddResource("cron", func(ctx context.Context) error { return sched.Stop(ctx) })

		<-a.Context().Done()
		return nil
	})
}
