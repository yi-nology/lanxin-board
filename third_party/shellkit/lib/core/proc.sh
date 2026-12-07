#!/usr/bin/env bash
#
# 进程组 / 看门狗原语：后台引导、整组停止、带退避的自愈。
#
# 为什么单独一层：svc_* 是 systemd/launchd 的**服务单元**管理（写 unit 文件、
# 交给服务管理器拉起）；这一层是**裸进程** —— 设备侧启动脚本手写
# 「nohup ... & + pid 文件 + 探活循环」的那一层。两层语义不同，名字不能混：
# svc_start 已经被 systemd 语义占用了（改了它等于改掉既有调用方的行为）。
#
# 这一层要解决的三件事，每一件手写都踩过坑：
#   1. 后台引导：脱离终端（关掉终端不能把它带死）、记 pid 文件；
#   2. 整组停止：只 kill 主进程 ⇒ 子进程残留、端口还占着；
#   3. 看门狗自愈：探活失败与探活超时不分、重启风暴没有退避、僵尸 pid 文件没清。
#
# 进程组怎么来的：bash 的作业控制（set -m）让后台任务**自带进程组**，
# 组 id 就是它的 pid ⇒ 整组停止就是 kill -- -PGID。
# 不用 setsid：macOS 没有这个命令（util-linux 才有），而作业控制两个平台都有。
#
# 落点：pid 文件与日志放在 $SHELLKIT_PROC_DIR
# （默认 ${TMPDIR:-/tmp}/shellkit-proc-<uid>，权限 700）。/tmp 是共享目录 ⇒
# 名字必须先过校验，目录也不能是软链（软链会把 pid 文件写到别处去）。
#
# 边界：**POSIX/ash 侧另有一份同名实现**（lib/posix/shellkit-posix.sh，
# v1.4.0 起）—— 它没有作业控制，靠 setsid 拿进程组、拿不到时只停主进程，
# 状态从 /proc/<pid>/stat 读。两份**不要同时加载**（同名 ⇒ 后定义覆盖先定义），
# 能力清单 lib/posix/capabilities.tsv 里逐条写着限制。

# _sk_proc_dir_trusted DIR —— 这个**已经存在**的目录能不能当运行时目录
#
#   只看「不是软链」不够：/tmp 是共享目录，攻击者可以**先把目录建好**
#   （自己所有、777）⇒ 我们 mkdir -p 对已存在的目录什么也不做 ⇒ pid 文件
#   落在别人的目录里 ⇒ 他能改写内容（-1、别人的 pid），而 proc_stop 会照单执行。
#   判据三条：所有者是当前用户、组与其他人都**不可写**、取不到属性就不可信。
#   （只读权限放行：755 是 mkdir -p 的默认结果，pid 文件本身是 600。）
# @exitcode 0 可信；1 不可信
_sk_proc_dir_trusted() {
  local __d="${1:-}" __uid __owner __mode __perm __gw __ow
  __uid=$(id -u 2>/dev/null) || return 1
  [ -n "$__uid" ] || return 1
  __owner=$(stat -c '%u' "$__d" 2>/dev/null) || __owner=$(stat -f '%u' "$__d" 2>/dev/null) || return 1
  [ "$__owner" = "$__uid" ] || return 1
  __mode=$(stat -c '%a' "$__d" 2>/dev/null) || __mode=$(stat -f '%Lp' "$__d" 2>/dev/null) || __mode=""
  case "$__mode" in
    '' | *[!0-7]*) return 1 ;;
  esac
  [ "${#__mode}" -ge 3 ] || return 1
  # 只取最后三位（BSD 的 %Lp 可能带 setuid 位，形状是 4 位）
  __perm=${__mode#"${__mode%???}"}
  __gw=${__perm#?}
  __gw=${__gw%?}
  __ow=${__perm#??}
  # 字面量而不是区间：区间按 locale 的排序规则解释（坑 26）
  case "$__gw" in
    2 | 3 | 6 | 7) return 1 ;;
  esac
  case "$__ow" in
    2 | 3 | 6 | 7) return 1 ;;
  esac
  return 0
}

# _sk_proc_dir —— 运行时目录（pid 文件与日志都在这儿）
# @exitcode 0 成功（stdout 是目录）
# @exitcode 3 建不出来 / 是软链 / 不是当前用户所有、或组/其他人可写
_sk_proc_dir() {
  local __d="${SHELLKIT_PROC_DIR:-}"
  if [ -z "$__d" ]; then
    __d="${TMPDIR:-/tmp}/shellkit-proc-$(id -u 2>/dev/null || printf '0')"
  fi
  if [ -L "$__d" ]; then
    log_error "$(_t 'refusing to use a symlinked runtime directory'): $__d"
    return "$SK_PRECOND"
  fi
  if [ ! -d "$__d" ]; then
    mkdir -p "$__d" 2>/dev/null || {
      log_error "$(_t 'cannot create the runtime directory'): $__d"
      return "$SK_PRECOND"
    }
    chmod 700 "$__d" 2>/dev/null || true
  fi
  # 「建得出来」不等于「可以信任」：目录可能本来就存在（别人建的）。
  # 建完也要验 —— 建与验之间被抢先落一个同名目录，就是同一个洞。
  if ! _sk_proc_dir_trusted "$__d"; then
    log_error "$(_t 'refusing to use an unsafe runtime directory (must be owned by the current user and not writable by other users)'): $__d"
    return "$SK_PRECOND"
  fi
  printf '%s' "$__d"
}

# _sk_proc_valid_name NAME —— 名字能不能当文件名的组成部分
#   名字会变成路径（<name>.pid）⇒ 带 / 或 .. 的名字能写到目录之外。
# @exitcode 0 合法；1 非法
_sk_proc_valid_name() {
  case "${1:-}" in
    '' | . | ..) return 1 ;;
    *[!A-Za-z0-9._-]*) return 1 ;;
  esac
  return 0
}

# _sk_proc_valid_pid PID —— pid 文件里的**内容**能不能当 pid 用
#
#   pid 文件是磁盘上的状态，不是我们手里的变量：内容必须**只**是正整数。
#   一个 `-1` 就够出事：kill -0 -1 表示「对当前用户能发信号的所有进程查一次」
#   ⇒ 成功返回 0 ⇒ _sk_proc_alive 判成「还活着」；接着 proc_stop 的 `kill -TERM -1`
#   会把**调用方自己的所有进程**一起打掉（含调用方）。
#   `0` 同样危险（kill 0 = 发给整个进程组），`12 34`、`abc`、空串都不该被当成 pid。
# @exitcode 0 合法；1 非法
_sk_proc_valid_pid() {
  case "${1:-}" in
    '' | *[!0-9]*) return 1 ;;
    0*) return 1 ;;
  esac
  return 0
}

# _sk_proc_alive PID —— 这个 pid 上还有活进程吗
#   僵尸不算活着：kill -0 对僵尸也成功（它还在进程表里），
#   而「僵尸 pid 文件没清」正是手写看门狗最常见的坑。
#
#   ps 报不出状态时（没装 procps 的精简容器）分不出僵尸与活进程
#   ⇒ 退化成 kill -0（判据变粗：僵尸会被当成活着，pid 文件不会自动清）。
#   这一层的主库版不进 POSIX 子集（POSIX 侧另有同名实现），
#   但它服务的就是设备侧启动脚本 —— 那些机器上的
#   ps 常常只有 busybox 那点能力，所以这里**必须能退化**：不能因为
#   「查不到状态」就把所有进程判成死了（那等于这一层在设备侧完全不可用）。
#
#   取 ps 输出的**最后一行**：busybox 的 ps 不认 `stat=` 的表头抑制，
#   会先打一行表头（STAT）再打真状态 ⇒ 表头在前、状态在后。
#   取全部输出会把表头拼在状态前面（STATZ+）⇒ 僵尸就再也认不出来了
#   —— 而「僵尸 pid 文件清不掉」正是这一层要根治的坑（坑 3）。
# @exitcode 0 活着；1 没了
_sk_proc_alive() {
  local __pid="${1:-}" __st
  # 先判内容再问内核：kill -0 对 -1 / 0 这种「不是 pid 的 pid」也会成功
  _sk_proc_valid_pid "$__pid" || return 1
  kill -0 "$__pid" 2>/dev/null || return 1
  __st=$(ps -o stat= -p "$__pid" 2>/dev/null | tail -n 1 | tr -d '[:space:]')
  case "$__st" in
    Z*) return 1 ;;
  esac
  return 0
}

# _sk_proc_self_pgid —— 调用方自己所在的进程组
#   组杀之前必须先问这一句：目标那个组是不是**我们自己的组**？
#   是的话 kill -- -PGID 会把调用方一起杀掉 —— 静默自杀：
#   脚本被自己组的 SIGTERM 打死，退出码 143，看起来像「被信号停掉」，
#   实际上是我们自己动的手。
# @exitcode 0 成功（stdout 是 pgid）；1 取不到（ps 不支持 / 进程没了）
_sk_proc_self_pgid() {
  local __pgid
  __pgid=$(ps -o pgid= -p "$$" 2>/dev/null | tr -d '[:space:]')
  [ -n "$__pgid" ] || return 1
  printf '%s' "$__pgid"
}

# _sk_proc_group_of PID —— 这个进程能不能「整组停」
#
#   判据只有这一处（别在别处再写一遍）：
#     目标自己就是组长（pgid == pid）**且**那个组不是调用方自己的组。
#   两条都满足才允许 kill -- -PGID。
#
#   stdout：pgid（可以整组停时）｜空串（不能整组停 ⇒ 只能只杀那个 pid）
# @exitcode 0 可以整组停（stdout 是 pgid）；1 不行
_sk_proc_group_of() {
  local __pid="${1:-}" __pgid __self
  _sk_proc_valid_pid "$__pid" || return 1
  __pgid=$(ps -o pgid= -p "$__pid" 2>/dev/null | tr -d '[:space:]')
  [ -n "$__pgid" ] || return 1
  [ "$__pgid" = "$__pid" ] || return 1
  __self=$(_sk_proc_self_pgid) || return 1
  [ -n "$__self" ] || return 1
  [ "$__pgid" != "$__self" ] || return 1
  printf '%s' "$__pgid"
  return 0
}

# _sk_proc_group_pids PGID —— 这个组里还有哪些 pid
#   ps 不支持这个输出格式时输出为空（调用方按「查不到」处理）。
#   不用 grep -q：命中即退会把上游 SIGPIPE 打死（坑 5）。
# @exitcode 0 总是成功（stdout 是 pid 列表，可能为空）
_sk_proc_group_pids() {
  local __pgid="${1:-}"
  [ -n "$__pgid" ] || return 0
  ps -A -o pid=,pgid= 2>/dev/null | awk -v g="$__pgid" '$2 == g { print $1 }' 2>/dev/null
  return 0
}

# _sk_proc_group_busy PGID —— 这个组里还有活着的进程吗（僵尸不算）
# @exitcode 0 还有；1 没有 / 查不到
_sk_proc_group_busy() {
  local __pgid="${1:-}" __pid
  [ -n "$__pgid" ] || return 1
  while IFS= read -r __pid; do
    [ -n "$__pid" ] || continue
    if _sk_proc_alive "$__pid"; then
      return 0
    fi
  done <<EOF
$(_sk_proc_group_pids "$__pgid")
EOF
  return 1
}

# _sk_proc_pid_file DIR NAME —— pid 文件路径
# @exitcode 0 总是成功（stdout 是路径）
_sk_proc_pid_file() {
  printf '%s/%s.pid' "${1:-}" "${2:-}"
}

# _sk_proc_id_file DIR NAME —— 身份文件路径（记录启动标识，用来识别 pid 复用）
#   为什么不塞进 pid 文件：pid 文件是**既有约定**（单行数字，用户与脚本会 cat 它）
#   ⇒ 加内容等于改格式；单开一个文件是纯增量，老版本起的进程没有它也能停。
# @exitcode 0 总是成功（stdout 是路径）
_sk_proc_id_file() {
  printf '%s/%s.start' "${1:-}" "${2:-}"
}

# _sk_proc_start_token PID —— 这个 pid 的「启动标识」
#
#   pid 会被复用：pid 文件里那个数字对应的进程死了之后，同一个 pid 可能落到
#   别的进程上 ⇒ 只凭数字就 kill 会打到无关进程上。启动标识是「这个 pid 这一次
#   启动」留下的痕迹，pid 被复用后必然不同。
#
#   取法按平台分叉（不能把 Linux 的判断直接搬到 macOS）：
#     Linux     —— /proc/<pid>/stat 的第 20 段（去掉 pid 与 comm 之后）：
#                  开机以来的时钟滴答数；
#     BSD/macOS —— ps -o lstart=（LC_ALL=C 钉死措辞、TZ=UTC 钉住时区：
#                  lstart 是给人看的文本，措辞随 locale 变、时间随时区变 ⇒
#                  不钉死就会出现「同一进程两个 token」⇒ 自己起的进程反而停不掉）。
#                  精度到秒 ⇒ 同一秒内被复用的 pid 认不出来（已知边界）。
#   取不到返回 1：调用方据此退化成「只凭 pid」（老行为），不新增失败面。
# @exitcode 0 成功（stdout 是 token）；1 取不到
_sk_proc_start_token() {
  local __pid="${1:-}" __rest
  _sk_proc_valid_pid "$__pid" || return 1
  __rest=$(sed 's/^.*) //' "/proc/$__pid/stat" 2>/dev/null || true)
  if [ -n "$__rest" ]; then
    # shellcheck disable=SC2086
    set -- $__rest
    if [ "$#" -ge 20 ]; then
      printf 'lin:%s' "${20}"
      return 0
    fi
  fi
  __rest=$(LC_ALL=C TZ=UTC ps -o lstart= -p "$__pid" 2>/dev/null | tail -n 1 | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
  [ -n "$__rest" ] || return 1
  printf 'ps:%s' "$__rest"
}

# _sk_proc_identity_ok DIR NAME PID —— pid 文件里那个 pid 还是当初那一个进程吗
#
#   身份文件不存在（老版本起的进程）或读不出启动标识 ⇒ 判不了 ⇒ 放行（老行为）。
#   判得了就必须逐字相同：不同就是「pid 被复用了」⇒ 调用方不许 kill。
# @exitcode 0 是同一个（或判不了）；1 不是
_sk_proc_identity_ok() {
  local __dir="${1:-}" __name="${2:-}" __pid="${3:-}" __rec __cur
  __rec=$(cat "$(_sk_proc_id_file "$__dir" "$__name")" 2>/dev/null || true)
  [ -n "$__rec" ] || return 0
  __cur=$(_sk_proc_start_token "$__pid") || return 0
  [ "$__rec" = "$__cur" ]
}

# proc_start NAME COMMAND... —— 后台拉起一个进程组
#
# 脱离终端：nohup 忽略 SIGHUP + 标准输入接 /dev/null + 作业控制让它自带进程组。
# pid 文件：$DIR/NAME.pid（原子写）。日志：$DIR/NAME.log（**追加**，不截断 ——
# 截断会把上次的现场抹掉，出事时没得查）。
#
# @exitcode 0 成功（进程已拉起）
# @exitcode 2 用法错（名字非法 / 没有命令）
# @exitcode 3 前置条件不满足（已经在跑 / 运行目录不可用 / 命令不存在）
# @exitcode 1 拉起失败（命令自己起不来）
# @stability stable
proc_start() {
  local __name="${1:-}" __dir __pidfile __idfile __logfile __pid __pgid __token __had_m=0
  _sk_need_args "$#" 2 "proc_start NAME COMMAND..." || return $?
  __name=$1
  shift
  if ! _sk_proc_valid_name "$__name"; then
    log_error "$(_t 'invalid process name'): $__name"
    return "$SK_USAGE"
  fi
  if ! require_cmd "${1:-}"; then
    return "$SK_PRECOND"
  fi
  __dir=$(_sk_proc_dir) || return $?
  __pidfile=$(_sk_proc_pid_file "$__dir" "$__name")
  __idfile=$(_sk_proc_id_file "$__dir" "$__name")
  __logfile="$__dir/$__name.log"
  # 路径边界守卫：pid 文件是 <name>.pid，名字已校验过（不含 / 与 ..）
  if ! _sk_fs_rel_safe "$__name.pid"; then
    log_error "$(_t 'invalid process name'): $__name"
    return "$SK_USAGE"
  fi
  if [ -L "$__pidfile" ]; then
    log_error "$(_t 'refusing to write through a symlink'): $__pidfile"
    return "$SK_PRECOND"
  fi
  # 已经在跑 ⇒ 不再拉第二份（两份进程抢同一个端口）
  if [ -f "$__pidfile" ]; then
    __pid=$(cat "$__pidfile" 2>/dev/null || true)
    # 「还活着」还不够：那个 pid 可能已经被别人复用了 —— 复用后 kill 会打到无关进程
    if _sk_proc_alive "$__pid" && _sk_proc_identity_ok "$__dir" "$__name" "$__pid"; then
      log_error "$(_t 'the process is already running'): $__name ($__pid)"
      return "$SK_PRECOND"
    fi
    # 僵尸 pid 文件 / 复用后的旧 pid：清掉，否则下次 start 会误判「已经在跑」
    rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
  fi
  # 作业控制：后台任务自带进程组（组 id = 它的 pid）⇒ 整组停止才做得到
  case "$-" in
    *m*) __had_m=1 ;;
  esac
  set -m
  nohup "$@" >>"$__logfile" 2>&1 </dev/null &
  __pid=$!
  if [ "$__had_m" = "0" ]; then
    set +m
  fi
  # 组 id 必须是它自己 —— 不是的话整组停止会退化成只停主进程（子进程残留）
  __pgid=$(ps -o pgid= -p "$__pid" 2>/dev/null | tr -d '[:space:]')
  if [ -z "$__pgid" ] || [ "$__pgid" != "$__pid" ]; then
    log_warn "$(_t 'the process group is unavailable; only the main process can be stopped'): $__name"
  fi
  # 启动标识在写 pid 文件之前取：之后进程可能已经被系统回收、pid 被复用
  __token=$(_sk_proc_start_token "$__pid") || __token=""
  if ! fs_atomic_write "$__pidfile" "$__pid
" 600; then
    kill "$__pid" 2>/dev/null || true
    rm -f "$__idfile" 2>/dev/null || true
    return 1
  fi
  # 身份文件是纯增量：写不进去不影响启动（退化成「只凭 pid」的老行为），但要出声
  if [ -n "$__token" ]; then
    fs_atomic_write "$__idfile" "$__token
" 600 || log_warn "$(_t 'cannot record the process start time; the pid is the only identity'): $__name"
  else
    rm -f "$__idfile" 2>/dev/null || true
  fi
  # 拉起来就退出（命令本身有问题：不存在、参数错、立刻崩）⇒ 明确报错
  sleep 0.3
  if ! _sk_proc_alive "$__pid"; then
    # 整组清掉：命令自己起来就崩，但它可能已经派生了子进程 ——
    # 只杀主进程会留下孤儿（端口还占着，正是这一层要根治的坑）
    __pgid=$(_sk_proc_group_of "$__pid") || __pgid=""
    if [ -n "$__pgid" ]; then
      kill -TERM -- "-$__pgid" 2>/dev/null || true
    else
      kill -TERM "$__pid" 2>/dev/null || true
    fi
    rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
    log_error "$(_t 'the process exited immediately'): $__name (see $__logfile)"
    return 1
  fi
  return 0
}

# proc_stop NAME —— 停掉整个进程组
#
# 只 kill 主进程 ⇒ 子进程残留、端口还占着 —— 这是手写最常见的坑。
# 这里先给整组 TERM，留收尾的时间；还在就 KILL 整组。
#
# 「整组停」有两条硬约束（判据在 _sk_proc_group_of，只此一处）：
#   目标得自己就是组长，且那个组不是**我们自己的组** ——
#   否则 kill -- -PGID 会把调用方一起杀掉（静默自杀，退出码 143）。
#   满足不了就退化成只杀那个 pid（宁可留子进程，也不能自杀）。
#
# @exitcode 0 已停（或本来就没在跑）
# @exitcode 2 用法错
# @exitcode 3 停不掉（TERM 与 KILL 之后还在）
# @stability stable
proc_stop() {
  local __name="${1:-}" __dir __pidfile __idfile __pid __pgid __i=0 __alive=0
  _sk_need_args "$#" 1 "proc_stop NAME" || return $?
  __name=$1
  if ! _sk_proc_valid_name "$__name"; then
    log_error "$(_t 'invalid process name'): $__name"
    return "$SK_USAGE"
  fi
  __dir=$(_sk_proc_dir) || return $?
  __pidfile=$(_sk_proc_pid_file "$__dir" "$__name")
  __idfile=$(_sk_proc_id_file "$__dir" "$__name")
  # 没有 pid 文件 ⇒ 没在跑（停一个没跑的东西是成功，不是错误）
  [ -f "$__pidfile" ] || return 0
  __pid=$(cat "$__pidfile" 2>/dev/null || true)
  # 文件的**内容**不可信：不是正整数就当没有（kill -0 -1 会成功 ⇒ 判成「活着」，
  # 随后 kill -TERM -1 会打掉调用方自己的所有进程）
  if ! _sk_proc_valid_pid "$__pid"; then
    log_warn "$(_t 'the pid file does not contain a valid pid; removing it'): $__pidfile"
    rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
    return 0
  fi
  # 是正整数也还不够：那个 pid 可能已经被别的进程复用
  if ! _sk_proc_identity_ok "$__dir" "$__name" "$__pid"; then
    log_warn "$(_t 'the recorded pid now belongs to another process; not stopping it'): $__name ($__pid)"
    rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
    return 0
  fi
  if ! _sk_proc_alive "$__pid"; then
    rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
    return 0
  fi
  __pgid=$(_sk_proc_group_of "$__pid") || __pgid=""
  if [ -n "$__pgid" ]; then
    kill -TERM -- "-$__pgid" 2>/dev/null || kill -TERM "$__pid" 2>/dev/null || true
  else
    kill -TERM "$__pid" 2>/dev/null || true
  fi
  # 等它收尾（最多 10 秒）：主进程没了还不够 —— 组里可能还有子进程在跑
  while [ "$__i" -lt 100 ]; do
    __alive=0
    _sk_proc_alive "$__pid" && __alive=1
    if [ "$__alive" = "0" ] && [ -n "$__pgid" ] && _sk_proc_group_busy "$__pgid"; then
      __alive=1
    fi
    [ "$__alive" = "0" ] && break
    sleep 0.1
    __i=$((__i + 1))
  done
  __alive=0
  _sk_proc_alive "$__pid" && __alive=1
  if [ "$__alive" = "0" ] && [ -n "$__pgid" ] && _sk_proc_group_busy "$__pgid"; then
    __alive=1
  fi
  if [ "$__alive" = "1" ]; then
    if [ -n "$__pgid" ]; then
      kill -KILL -- "-$__pgid" 2>/dev/null || kill -KILL "$__pid" 2>/dev/null || true
    else
      kill -KILL "$__pid" 2>/dev/null || true
    fi
    # KILL 之后再看一眼：还在就如实报停不掉（退出码 3），别假装成功
    __i=0
    while [ "$__i" -lt 20 ]; do
      __alive=0
      _sk_proc_alive "$__pid" && __alive=1
      if [ "$__alive" = "0" ] && [ -n "$__pgid" ] && _sk_proc_group_busy "$__pgid"; then
        __alive=1
      fi
      [ "$__alive" = "0" ] && break
      sleep 0.1
      __i=$((__i + 1))
    done
    if [ "$__alive" = "1" ]; then
      log_error "$(_t 'cannot stop the process'): $__name ($__pid)"
      return "$SK_PRECOND"
    fi
  fi
  rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
  return 0
}

# proc_is_running NAME —— 探活
#
# 僵尸 pid 文件会被清掉：文件还在、进程早没了 —— 手写看门狗最常见的另一种坑
#（探活永远失败，但没人清理，重启就一直起不来）。
#
# @exitcode 0 在跑
# @exitcode 1 没在跑（僵尸 pid 文件会被清掉）
# @exitcode 2 用法错
# @exitcode 3 运行目录不可用
# @stability stable
proc_is_running() {
  local __name="${1:-}" __dir __pidfile __idfile __pid
  _sk_need_args "$#" 1 "proc_is_running NAME" || return $?
  __name=$1
  if ! _sk_proc_valid_name "$__name"; then
    log_error "$(_t 'invalid process name'): $__name"
    return "$SK_USAGE"
  fi
  __dir=$(_sk_proc_dir) || return $?
  __pidfile=$(_sk_proc_pid_file "$__dir" "$__name")
  __idfile=$(_sk_proc_id_file "$__dir" "$__name")
  [ -f "$__pidfile" ] || return 1
  __pid=$(cat "$__pidfile" 2>/dev/null || true)
  # 内容不是正整数 / pid 已被复用 ⇒ 都不是「我们的进程还在跑」
  if ! _sk_proc_valid_pid "$__pid" || ! _sk_proc_identity_ok "$__dir" "$__name" "$__pid"; then
    rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
    return 1
  fi
  if _sk_proc_alive "$__pid"; then
    return 0
  fi
  rm -f "$__pidfile" "$__idfile" 2>/dev/null || true
  return 1
}

# proc_watchdog [--interval SEC] [--max-backoff SEC] [--max-restarts N] NAME COMMAND...
#
# 看门狗：进程挂了拉起来，带退避。
#
# 退避：连续失败时按 1→2→4… 翻倍（上限 --max-backoff）——
# 没有退避的重启是**风暴**：进程起来就崩 ⇒ 无限循环重启，把机器打满。
# 进程连续活过几个周期 ⇒ 退避归零（不是一直用最大退避）。
#
# --max-restarts N：连续 N 次拉起失败就放弃并返回非 0（0 = 不限）。
# 无人值守设备上「放弃了」必须有人看得见，所以放弃时是**非 0 退出**。
#
# @exitcode 0 被信号停掉（正常退出）
# @exitcode 2 用法错
# @exitcode 1 放弃（连续拉起失败超过上限）
# @stability stable
proc_watchdog() {
  local __interval=5 __maxbackoff=60 __maxrestarts=0 __name __dir __pid
  local __backoff=1 __consec=0 __up=0 __rc=0
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --interval)
        shift
        __interval="${1:-}"
        ;;
      --max-backoff)
        shift
        __maxbackoff="${1:-}"
        ;;
      --max-restarts)
        shift
        __maxrestarts="${1:-}"
        ;;
      -h | --help)
        printf '%s\n' "$(_t 'Usage'): proc_watchdog [--interval SEC] [--max-backoff SEC] [--max-restarts N] NAME COMMAND..."
        return 0
        ;;
      --)
        shift
        break
        ;;
      *)
        break
        ;;
    esac
    shift
  done
  _sk_need_args "$#" 2 "proc_watchdog [options] NAME COMMAND..." || return $?
  __name=$1
  shift
  if ! _sk_proc_valid_name "$__name"; then
    log_error "$(_t 'invalid process name'): $__name"
    return "$SK_USAGE"
  fi
  case "$__interval" in
    '' | *[!0-9]*)
      log_error "$(_t 'invalid interval'): $__interval"
      return "$SK_USAGE"
      ;;
  esac
  case "$__maxbackoff" in
    '' | *[!0-9]*)
      log_error "$(_t 'invalid backoff'): $__maxbackoff"
      return "$SK_USAGE"
      ;;
  esac
  case "$__maxrestarts" in
    '' | *[!0-9]*)
      log_error "$(_t 'invalid restart limit'): $__maxrestarts"
      return "$SK_USAGE"
      ;;
  esac
  # 0 秒间隔是热循环（100% CPU），0 秒退避是重启风暴 —— 两个都不接受
  if [ "$__interval" -lt 1 ]; then
    log_error "$(_t 'invalid interval'): $__interval"
    return "$SK_USAGE"
  fi
  if [ "$__maxbackoff" -lt 1 ]; then
    log_error "$(_t 'invalid backoff'): $__maxbackoff"
    return "$SK_USAGE"
  fi
  # 被停时把子进程也带走 —— 留下一个孤儿占着端口，比不停更糟
  trap_push "proc_stop '$__name'" || true
  trap_install || true
  while :; do
    if ! proc_is_running "$__name"; then
      if [ "$__consec" -gt 0 ]; then
        # 退避要看得见：没有退避的重启是风暴，运维要能看出「在等」
        log_info "$(_t 'waiting before the next restart'): $__backoff s"
        sleep "$__backoff"
      fi
      if proc_start "$__name" "$@"; then
        __up=0
      else
        # 失败计数只加一次（下面那个「没在跑」的分支统一加）——
        # 两处都加会把一次失败算成两次，--max-restarts 的上限就少了一半
        log_error "$(_t 'the watchdog could not start the process'): $__name"
      fi
    fi
    sleep "$__interval"
    if proc_is_running "$__name"; then
      __up=$((__up + 1))
      if [ "$__up" -ge 3 ]; then
        # 连续活过三个周期 ⇒ 之前那次挂掉是偶发，退避归零
        __backoff=1
        __consec=0
      fi
    else
      __backoff=$((__backoff * 2))
      if [ "$__backoff" -gt "$__maxbackoff" ]; then
        __backoff=$__maxbackoff
      fi
      __consec=$((__consec + 1))
    fi
    if [ "$__maxrestarts" -gt 0 ] && [ "$__consec" -ge "$__maxrestarts" ]; then
      log_error "$(_t 'the watchdog gave up after too many failed restarts'): $__name"
      __rc=1
      break
    fi
  done
  proc_stop "$__name" || true
  return "$__rc"
}
