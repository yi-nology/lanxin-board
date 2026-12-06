#!/bin/sh
#
# shellkit 的 POSIX 子集：设备侧（busybox ash / dash / POSIX sh）能用的一小撮。
#
# 为什么单独一份：主库的基线是 Bash 3.2+，内部用了数组等 bash 专有语法
# （mapfile / printf -v / 大写展开 / local -n ...），在 busybox ash 上**根本解析不了**
# —— 不是「运行报错」，是「脚本起不来」。
#
# 设备侧脚本（NAS 的 start/stop、OpenWrt 的 init 脚本）是「装机即执行」的：
# 改坏的现场装不了 shellkit 补救 ⇒ 那边的脚本必须是**最保守**的那一份。
# 这一份就是那份保守实现：宁可少给能力，也不给一个在 ash 上会炸的函数。
#
# 这一份的规矩（tools/check_posix.sh 逐条查）：
#   - 只用 POSIX sh 语法：没有数组、没有 [[ ]]、没有 local、没有 printf -v、
#     没有大写展开、没有 mapfile、没有 += ；
#   - 没有 source（POSIX 用 .）；
#   - 函数里的自变量用**专属变量名**（没有 local，名字会串到别的函数里）。
#
# 入口统一：设备侧脚本是 #!/bin/sh，用 . 引这份库：
#
#     . /opt/pioneer/lib/shellkit-posix.sh
#     log_info "starting"
#     retry 3 my_command --flag
#
# 能用哪些函数：看同目录的 capabilities.tsv；运行时也能问：
#
#     if posix_capable net_download; then ... fi

# 最近一次 log_error 的内容，供调用方在退出前读取（与主库同名同义）
SK_ERRMSG=""

# ---- 日志（stdout 只给数据，日志一律 stderr）----

# _sk_posix_log_rank LEVEL —— 级别序号（数字大 = 更严重）
_sk_posix_log_rank() {
  case "${1:-info}" in
    debug) printf '10' ;;
    info) printf '20' ;;
    ok) printf '20' ;;
    warn) printf '30' ;;
    error) printf '40' ;;
    *) printf '20' ;;
  esac
}

# _sk_posix_should_log LEVEL —— 这个级别要不要打印
_sk_posix_should_log() {
  _sp_want=$(_sk_posix_log_rank "${1:-info}")
  _sp_have=$(_sk_posix_log_rank "${SHELLKIT_LOG_LEVEL:-info}")
  [ "$_sp_want" -ge "$_sp_have" ]
}

# _sk_posix_log LEVEL MESSAGE —— 打一行日志
_sk_posix_log() {
  printf '[%s] %s\n' "${1:-INFO}" "${2:-}" >&2
}

# log_info MESSAGE —— 普通信息
log_info() {
  _sk_posix_should_log info || return 0
  _sk_posix_log INFO "$*"
}

# log_ok MESSAGE —— 成功
log_ok() {
  _sk_posix_should_log info || return 0
  _sk_posix_log " OK " "$*"
}

# log_warn MESSAGE —— 警告
log_warn() {
  _sk_posix_should_log warn || return 0
  _sk_posix_log WARN "$*"
}

# log_error MESSAGE... —— 错误
#
# 与主库同一口径：收**全部**参数（主库是 "$*"），并把最后一条错误记进
# SK_ERRMSG（供调用方在退出前读取）。
log_error() {
  # 公开变量：供调用方在退出前读取最后一条错误（与主库同名同义）
  # shellcheck disable=SC2034
  SK_ERRMSG="$*"
  _sk_posix_should_log error || return 0
  _sk_posix_log ERROR "$*"
}

# log_debug MESSAGE —— 调试信息（默认级别 info ⇒ 不打印）
log_debug() {
  _sk_posix_should_log debug || return 0
  _sk_posix_log DEBUG "$*"
}

# log_section TITLE —— 小节标题
#
# 与主库同一形态：空行 + "==> 标题"（主库是 "==> %s"，这里曾写成 "== %s =="）
# ⇒ 同一份脚本在两边跑，日志长得不一样。
log_section() {
  _sk_posix_should_log info || return 0
  printf '\n==> %s\n' "${1:-}" >&2
}

# ---- 失败与前置条件 ----

# fail CODE MESSAGE... —— 报错并返回（不退出）
#
# 与主库**同一口径**：先退出码、后消息（主库是 `fail 3 "boom"`）。
# 曾经写成 `fail MESSAGE [CODE]` ⇒ 同一份调用在设备侧把 "3" 当消息、
# 把 "boom" 当退出码 ⇒ `return boom` 报 "numeric argument required"，
# 退出码变成 255（不是 3）—— 静默的退出码漂移。
fail() {
  _sp_fail_code=${1:-}
  if [ "$#" -gt 0 ]; then
    shift
  fi
  case "$_sp_fail_code" in
    '' | *[!0-9]*)
      log_error "invalid exit code: ${_sp_fail_code:-<empty>}"
      return 2
      ;;
  esac
  if [ "$_sp_fail_code" -gt 255 ]; then
    log_error "invalid exit code: $_sp_fail_code"
    return 2
  fi
  log_error "$*"
  return "$_sp_fail_code"
}

# die CODE MESSAGE... —— 报错并退出
#
# 与主库同一口径：先退出码、后消息（主库是 `die 3 "boom"`）。
die() {
  _sp_die_code=${1:-}
  if [ "$#" -gt 0 ]; then
    shift
  fi
  case "$_sp_die_code" in
    '' | *[!0-9]*)
      log_error "invalid exit code: ${_sp_die_code:-<empty>}"
      exit 2
      ;;
  esac
  if [ "$_sp_die_code" -gt 255 ]; then
    log_error "invalid exit code: $_sp_die_code"
    exit 2
  fi
  log_error "$*"
  exit "$_sp_die_code"
}

# ---- 清理栈 ----

_SK_POSIX_TRAP_CMDS=""

# trap_push COMMAND [ARG...] —— 登记一条退出时要执行的命令（后进先出）
#
# 与主库同一口径：存**整条命令**（主库存 "$*"）。曾只存 "$1" ⇒
# `trap_push rm -rf /tmp/x` 只登记了 "rm"，参数全丢 ⇒ 退出时执行的是错的命令。
trap_push() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    log_error "trap_push requires a command"
    return 2
  fi
  _SK_POSIX_TRAP_CMDS="$*
$_SK_POSIX_TRAP_CMDS"
  return 0
}

# _sk_posix_trap_forget COMMAND —— 从清理栈里摘掉一条命令
#
# 为什么需要：清理栈是「后进先出」的字符串拼接，**没有摘除能力**。
# 于是「手动释放了锁」这件事没法告诉清理栈 ⇒ 退出时清理栈照样会跑
# 那条 release ⇒ 而此时锁可能已经被**别人**拿到了 ⇒ 清理栈把别人持有的
# 锁删掉 ⇒ 互斥静默失效（#171）。
#
# 只摘除**整行完全相同**的那一条；栈里可能有同名命令的多次登记，
# 摘一次对应一次释放。
_sk_posix_trap_forget() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    return 2
  fi
  _sp_tf_target=$1
  _sp_tf_kept=""
  _sp_tf_rest=$_SK_POSIX_TRAP_CMDS
  while [ -n "$_sp_tf_rest" ]; do
    _sp_tf_line=$(printf '%s\n' "$_sp_tf_rest" | sed -n '1p')
    if [ "$_sp_tf_line" = "$_sp_tf_rest" ]; then
      _sp_tf_rest=""
    else
      _sp_tf_rest=$(printf '%s\n' "$_sp_tf_rest" | sed -n '2,\$p')
    fi
    if [ "$_sp_tf_line" != "$_sp_tf_target" ]; then
      if [ -z "$_sp_tf_kept" ]; then
        _sp_tf_kept=$_sp_tf_line
      else
        _sp_tf_kept="$_sp_tf_kept
$_sp_tf_line"
      fi
    fi
  done
  _SK_POSIX_TRAP_CMDS=$_sp_tf_kept
  return 0
}

# _sk_posix_trap_run —— 退出时的清理（保留原退出码）
_sk_posix_trap_run() {
  _sp_trap_status=$?
  trap - 0 1 2 15
  if [ -n "$_SK_POSIX_TRAP_CMDS" ]; then
    eval "$_SK_POSIX_TRAP_CMDS"
  fi
  exit "$_sp_trap_status"
}

# trap_install —— 装上退出/信号清理
trap_install() {
  trap '_sk_posix_trap_run' 0 1 2 15
  return 0
}

# ---- 重试 ----

# retry ATTEMPTS COMMAND... —— 失败重试
#
# 用法错（退出码 2）不重试 —— 重试一个用法错只是把同一个错误重复几遍。
# _sk_posix_uint —— 取一个非负整数（非法时用默认值）
_sk_posix_uint() {
  case "${1:-}" in
    '' | *[!0-9]*)
      printf '%s' "${2:-0}"
      return 0
      ;;
  esac
  printf '%s' "$1"
  return 0
}

# _sk_posix_retry_class —— 把退出码分类（success / timeout / failure）
#
# 与 bash core 的 _sk_retry_class 同一口径（#174）：
# 退出码 2 在 bash core 里是「用法错」⇒ 不是可重试的失败。
_sk_posix_retry_class() {
  _sp_rc_code=${1:-}
  case "$_sp_rc_code" in
    0)
      printf "success"
      return 0
      ;;
  esac
  if [ "$_sp_rc_code" = "${SHELLKIT_RETRY_TIMEOUT_CODE:-124}" ]; then
    printf "timeout"
    return 0
  fi
  printf "failure"
  return 0
}

# _sk_posix_retry_allowed —— 这个退出码允许重试吗
#
# 与 bash core 的 _sk_retry_allowed 同一口径（#174）：
#   SHELLKIT_RETRY_ON 非空 ⇒ 只有名单里的退出码才重试；
#   为空 ⇒ 用法错（2）与校验错不重试（重试它们只是把同一个错误重复几遍）。
_sk_posix_retry_allowed() {
  _sp_ra_code=$1
  _sp_ra_list=${SHELLKIT_RETRY_ON:-}
  if [ -n "$_sp_ra_list" ]; then
    case " $_sp_ra_list " in
      *" $_sp_ra_code "*) return 0 ;;
    esac
    return 1
  fi
  case "$_sp_ra_code" in
    2 | 3) return 1 ;;
  esac
  return 0
}

retry() {
  if [ "$#" -lt 2 ]; then
    log_error "usage: retry ATTEMPTS COMMAND..."
    return 2
  fi
  _sp_retry_n=$1
  shift
  case "$_sp_retry_n" in
    '' | *[!0-9]*)
      log_error "invalid retry count: $_sp_retry_n"
      return 2
      ;;
  esac
  if [ "$_sp_retry_n" -lt 1 ]; then
    log_error "invalid retry count: $_sp_retry_n"
    return 2
  fi
  # 退避与延迟上限（#174）：原来只有固定延迟 ⇒ 重试风暴没有上限。
  _sp_retry_max=$(_sk_posix_uint "${SHELLKIT_RETRY_MAX_DELAY:-30}" 30)
  _sp_retry_delay=$(_sk_posix_uint "${SHELLKIT_RETRY_DELAY:-1}" 1)
  _sp_retry_backoff=$(_sk_posix_uint "${SHELLKIT_RETRY_BACKOFF:-2}" 2)
  if [ "$_sp_retry_backoff" -lt 1 ]; then
    _sp_retry_backoff=1
  fi
  # 首个延迟也要夹：DELAY=100 / MAX=5 时以前第一次就白等 100 秒，
  # 「上限」看着生效、实际第一步没生效。
  if [ "$_sp_retry_delay" -gt "$_sp_retry_max" ]; then
    _sp_retry_delay=$_sp_retry_max
  fi
  _sp_retry_i=1
  while :; do
    _sp_retry_rc=0
    "$@" || _sp_retry_rc=$?
    _sp_retry_class=$(_sk_posix_retry_class "$_sp_retry_rc")
    if [ "$_sp_retry_rc" -eq 0 ]; then
      return 0
    fi
    if [ "$_sp_retry_i" -ge "$_sp_retry_n" ]; then
      log_error "giving up after retries: $_sp_retry_n (exit $_sp_retry_rc)"
      return "$_sp_retry_rc"
    fi
    # 不该重试的退出码（用法错 / 校验错）⇒ 立刻返回（#174）
    if ! _sk_posix_retry_allowed "$_sp_retry_rc"; then
      return "$_sp_retry_rc"
    fi
    if [ "$_sp_retry_class" = "timeout" ]; then
      log_warn "attempt timed out, retrying: $_sp_retry_i/$_sp_retry_n (exit $_sp_retry_rc, next in ${_sp_retry_delay}s)"
    else
      log_warn "attempt failed, retrying: $_sp_retry_i/$_sp_retry_n (exit $_sp_retry_rc, next in ${_sp_retry_delay}s)"
    fi
    if [ "$_sp_retry_delay" -gt 0 ]; then
      sleep "$_sp_retry_delay"
    fi
    _sp_retry_next=$((_sp_retry_delay * _sp_retry_backoff))
    if [ "$_sp_retry_next" -gt "$_sp_retry_max" ]; then
      _sp_retry_next=$_sp_retry_max
    fi
    _sp_retry_delay=$_sp_retry_next
    _sp_retry_i=$((_sp_retry_i + 1))
  done
}

# ---- 文件与目录 ----

# fs_ensure_dir DIR [MODE] —— 建目录（已存在就算成功）
fs_ensure_dir() {
  # 与主库同一口径：缺参数时报用法错（主库退 2 并打印用法行）
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    log_error "Usage: fs_ensure_dir DIR [MODE]"
    return 2
  fi
  if [ -d "$1" ]; then
    return 0
  fi
  mkdir -p "$1" || return 1
  if [ "$#" -ge 2 ] && [ -n "$2" ]; then
    chmod "$2" "$1" || return 1
  fi
  return 0
}

# fs_ensure_file FILE [CONTENT] —— 写文件（不存在才写）
fs_ensure_file() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    return 2
  fi
  if [ -f "$1" ]; then
    return 0
  fi
  if [ "$#" -ge 2 ]; then
    printf '%s\n' "$2" >"$1" || return 1
  else
    : >"$1" || return 1
  fi
  return 0
}

# ---- 下载与校验 ----

# net_sha256 FILE —— 算 sha256（stdout 是摘要）
net_sha256() {
  if [ "$#" -lt 1 ]; then
    return 2
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d ' ' -f1
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | cut -d ' ' -f1
  else
    return 1
  fi
}

# net_verify FILE SHA256 —— 校验（5 = 不一致）
net_verify() {
  if [ "$#" -lt 2 ]; then
    return 2
  fi
  # 期望值为空要单独报（与主库同一口径）：否则「文件不存在 + 没配校验和」
  # 会因为「算出来的也是空」而被判成**校验通过**。
  if [ -z "$2" ]; then
    log_error "no checksum configured for: $1"
    return 5
  fi
  _sp_v_sum=$(net_sha256 "$1") || {
    log_error "cannot compute checksum for: $1"
    return 5
  }
  if [ "$_sp_v_sum" = "$2" ]; then
    return 0
  fi
  log_error "checksum mismatch for: $1"
  return 5
}

# net_download URL DEST [SHA256] —— 下载（可选校验）
net_download() {
  if [ "$#" -lt 2 ]; then
    log_error "usage: net_download URL DEST [SHA256]"
    return 2
  fi
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$1" -o "$2" || return 1
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$2" "$1" || return 1
  else
    log_error "curl or wget is required to download"
    return 3
  fi
  if [ "$#" -ge 3 ] && [ -n "$3" ]; then
    net_verify "$2" "$3" || return $?
  fi
  return 0
}

# ---- 配置（环境变量 > 配置文件 > 默认值）----

_SK_POSIX_CONF=""

# conf_init FILE —— 指定配置文件
conf_init() {
  # 与主库的差异（有意为之，capabilities.tsv 里写明）：主库支持 dotenv 格式，
  # POSIX 子集只支持 env 风格（KEY=VALUE）⇒ 不支持的格式**显式拒绝**（退 2），
  # 而不是默默当 env 解析 —— 默默当 env 解析 ⇒ 取到的值悄悄不同。
  _sp_ci_file=""
  _sp_ci_format=auto
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --format)
        if [ "$#" -lt 2 ]; then
          log_error "Usage: conf_init FILE [--format env]"
          return 2
        fi
        _sp_ci_format=$2
        shift 2
        ;;
      --format=*)
        _sp_ci_format=${1#--format=}
        shift
        ;;
      -*)
        log_error "Usage: conf_init FILE [--format env]"
        return 2
        ;;
      *)
        if [ -n "$_sp_ci_file" ]; then
          log_error "Usage: conf_init FILE [--format env]"
          return 2
        fi
        _sp_ci_file=$1
        shift
        ;;
    esac
  done
  if [ -z "$_sp_ci_file" ]; then
    log_error "Usage: conf_init FILE [--format env]"
    return 2
  fi
  case "$_sp_ci_format" in
    auto | env) ;;
    *)
      log_error "unsupported configuration format: $_sp_ci_format (the POSIX subset supports env only)"
      return 2
      ;;
  esac
  _SK_POSIX_CONF=$_sp_ci_file
  return 0
}

# _sk_posix_valid_name NAME —— 合法的变量名吗（eval 之前必须查）
_sk_posix_valid_name() {
  case "${1:-}" in
    '' | *[!A-Za-z0-9_]*) return 1 ;;
  esac
  return 0
}

# conf_get_any KEY DEFAULT —— 取配置值
conf_get_any() {
  # 与主库同一口径：默认值可省（主库 `conf_get_any KEY` 退 0 并打印空行）。
  # 曾强制两个参数 ⇒ 同一个调用在设备侧退 2。
  if [ "$#" -lt 1 ]; then
    return 2
  fi
  _sp_c_default=${2:-}
  if ! _sk_posix_valid_name "$1"; then
    printf '%s\n' "$_sp_c_default"
    return 2
  fi
  # 环境变量优先。用 printenv 而不是 eval 间接引用：POSIX 没有 ${!var}，
  # eval 那一套既能注入又过不了 shellcheck 的 sh 方言；printenv 是标准命令，
  # 键名查过了，取不到就是取不到（不报错，落到配置文件与默认值）。
  _sp_c_env=$(printenv "$1" 2>/dev/null || true)
  if [ -n "$_sp_c_env" ]; then
    printf '%s\n' "$_sp_c_env"
    return 0
  fi
  if [ -n "$_SK_POSIX_CONF" ] && [ -r "$_SK_POSIX_CONF" ]; then
    while IFS= read -r _sp_c_line || [ -n "$_sp_c_line" ]; do
      case "$_sp_c_line" in
        "$1="*)
          printf '%s\n' "${_sp_c_line#*=}"
          return 0
          ;;
      esac
    done <"$_SK_POSIX_CONF"
  fi
  printf '%s\n' "$_sp_c_default"
  return 0
}

# ---- 版本比较（纯 POSIX 分段比较）----

# ver_cmp A B —— -1 / 0 / 1
# _sk_posix_ver_valid —— 版本号形状对不对
#
# 与 bash core 的 _sk_ver_valid 同一口径：核心必须以数字开头、
# 只含数字与点；后缀非空、无空标识符、无首尾点。
_sk_posix_ver_valid() {
  _sp_vv_v=$1
  _sp_vv_core=$_sp_vv_v
  case "$_sp_vv_v" in
    '' | *[!0-9A-Za-z.-]*) return 1 ;;
  esac
  case "$_sp_vv_v" in
    [0-9]*) ;;
    *) return 1 ;;
  esac
  case "$_sp_vv_v" in
    *-*)
      _sp_vv_core=${_sp_vv_v%%-*}
      _sp_vv_pre=${_sp_vv_v#*-}
      case "$_sp_vv_pre" in
        '' | .* | *. | *..*) return 1 ;;
      esac
      ;;
  esac
  case "$_sp_vv_core" in
    '' | *[!0-9.]*) return 1 ;;
  esac
  case "$_sp_vv_core" in
    [0-9]*) return 0 ;;
  esac
  return 1
}

# _sk_posix_ver_field —— 取核心的第 n 段（缺省补 0）
_sk_posix_ver_field() {
  _sp_vf_v=$1
  _sp_vf_n=$2
  _sp_vf_i=0
  while [ "$_sp_vf_i" -le "$_sp_vf_n" ]; do
    case "$_sp_vf_v" in
      *.*)
        _sp_vf_part=${_sp_vf_v%%.*}
        _sp_vf_v=${_sp_vf_v#*.}
        ;;
      *)
        _sp_vf_part=$_sp_vf_v
        _sp_vf_v=""
        ;;
    esac
    if [ "$_sp_vf_i" -eq "$_sp_vf_n" ]; then
      [ -n "$_sp_vf_part" ] || _sp_vf_part=0
      printf '%s' "$_sp_vf_part"
      return 0
    fi
    if [ -z "$_sp_vf_v" ]; then
      printf '%s' "0"
      return 0
    fi
    _sp_vf_i=$((_sp_vf_i + 1))
  done
  printf '%s' "0"
  return 0
}

# _sk_posix_ver_pre_cmp —— 预发布后缀比较（点分隔的标识符逐段比）
#
# 数字段按数值比（去掉前导零再比，否则 08 < 9 会判错）；
# 数字段 vs 字母段：数字段**更小**（semver 口径：1.0-alpha < 1.0-beta）；
# 字母段按字符串比。
_sk_posix_ver_pre_cmp() {
  _sp_pc_a=$1
  _sp_pc_b=$2
  while [ -n "$_sp_pc_a" ] || [ -n "$_sp_pc_b" ]; do
    case "$_sp_pc_a" in
      *.*)
        _sp_pc_x=${_sp_pc_a%%.*}
        _sp_pc_a=${_sp_pc_a#*.}
        ;;
      *)
        _sp_pc_x=$_sp_pc_a
        _sp_pc_a=""
        ;;
    esac
    case "$_sp_pc_b" in
      *.*)
        _sp_pc_y=${_sp_pc_b%%.*}
        _sp_pc_b=${_sp_pc_b#*.}
        ;;
      *)
        _sp_pc_y=$_sp_pc_b
        _sp_pc_b=""
        ;;
    esac
    if [ -z "$_sp_pc_x" ] && [ -n "$_sp_pc_y" ]; then
      printf '%s' "-1"
      return 0
    fi
    if [ -n "$_sp_pc_x" ] && [ -z "$_sp_pc_y" ]; then
      printf '%s' "1"
      return 0
    fi
    if [ -z "$_sp_pc_x" ]; then
      printf '%s' "0"
      return 0
    fi
    case "$_sp_pc_x" in
      *[!0-9]*)
        case "$_sp_pc_y" in
          *[!0-9]*)
            if [ "$_sp_pc_x" = "$_sp_pc_y" ]; then
              :
            elif [ "$_sp_pc_x" \!= "$_sp_pc_y" ]; then
              # POSIX 不定义字符串的 < 比较（shellcheck SC3012：\< 在 POSIX sh 里
              # 是未定义行为，dash 与 ash 的行为也不保证一致）⇒ 改用 sort 的
              # 字典序：sort 在 POSIX 里是**指定**的（按当前 locale 的 collation）。
              if printf '%s\n%s\n' "$_sp_pc_x" "$_sp_pc_y" | sort | head -n 1 | grep -qxF "$_sp_pc_x"; then
                printf '%s' "-1"
                return 0
              fi
              printf '%s' "1"
              return 0
            fi
            ;;
          *)
            printf '%s' "1"
            return 0
            ;;
        esac
        ;;
      *)
        case "$_sp_pc_y" in
          *[!0-9]*)
            printf '%s' "-1"
            return 0
            ;;
          *)
            # 去前导零：**不能**用 $((10#...)) —— 那是 bash 扩展，
            # dash / busybox ash 不认（实测报 "arithmetic expression:
            # expecting EOF" ⇒ 整个比较静默返回空）。
            # POSIX 的做法：把前导零剥掉；全零就是 0。
            _sp_pc_nx=$_sp_pc_x
            while [ "${_sp_pc_nx#0}" != "$_sp_pc_nx" ] && [ "${#_sp_pc_nx}" -gt 1 ]; do
              _sp_pc_nx=${_sp_pc_nx#0}
            done
            _sp_pc_ny=$_sp_pc_y
            while [ "${_sp_pc_ny#0}" != "$_sp_pc_ny" ] && [ "${#_sp_pc_ny}" -gt 1 ]; do
              _sp_pc_ny=${_sp_pc_ny#0}
            done
            if [ "$_sp_pc_nx" -lt "$_sp_pc_ny" ]; then
              printf '%s' "-1"
              return 0
            fi
            if [ "$_sp_pc_nx" -gt "$_sp_pc_ny" ]; then
              printf '%s' "1"
              return 0
            fi
            ;;
        esac
        ;;
    esac
  done
  printf '%s' "0"
  return 0
}

ver_cmp() {
  if [ "$#" -lt 2 ]; then
    return 2
  fi
  # 剥 v / V 前缀（bash core 同一口径：#173）
  _sp_vc_a=$1
  _sp_vc_b=$2
  case "$_sp_vc_a" in
    v*) _sp_vc_a=${_sp_vc_a#v} ;;
    V*) _sp_vc_a=${_sp_vc_a#V} ;;
  esac
  case "$_sp_vc_b" in
    v*) _sp_vc_b=${_sp_vc_b#v} ;;
    V*) _sp_vc_b=${_sp_vc_b#V} ;;
  esac
  if ! _sk_posix_ver_valid "$_sp_vc_a" || ! _sk_posix_ver_valid "$_sp_vc_b"; then
    return 2
  fi
  # 核心与预发布分开比（bash core 同一口径：#173）
  _sp_vc_core_a=$_sp_vc_a
  _sp_vc_core_b=$_sp_vc_b
  _sp_vc_pre_a=""
  _sp_vc_pre_b=""
  case "$_sp_vc_a" in
    *-*)
      _sp_vc_core_a=${_sp_vc_a%%-*}
      _sp_vc_pre_a=${_sp_vc_a#*-}
      ;;
  esac
  case "$_sp_vc_b" in
    *-*)
      _sp_vc_core_b=${_sp_vc_b%%-*}
      _sp_vc_pre_b=${_sp_vc_b#*-}
      ;;
  esac
  _sp_vc_i=0
  while [ "$_sp_vc_i" -lt 32 ]; do
    _sp_vc_x=$(_sk_posix_ver_field "$_sp_vc_core_a" "$_sp_vc_i")
    _sp_vc_y=$(_sk_posix_ver_field "$_sp_vc_core_b" "$_sp_vc_i")
    if [ "$_sp_vc_x" -lt "$_sp_vc_y" ]; then
      printf '%s\n' -1
      return 0
    fi
    if [ "$_sp_vc_x" -gt "$_sp_vc_y" ]; then
      printf '%s\n' 1
      return 0
    fi
    _sp_vc_i=$((_sp_vc_i + 1))
  done
  # 核心相等，接着比预发布（semver 口径：正式版 > 同核心的预发布）
  if [ -z "$_sp_vc_pre_a" ] && [ -z "$_sp_vc_pre_b" ]; then
    printf '%s\n' 0
    return 0
  fi
  if [ -z "$_sp_vc_pre_a" ]; then
    printf '%s\n' 1
    return 0
  fi
  if [ -z "$_sp_vc_pre_b" ]; then
    printf '%s\n' -1
    return 0
  fi
  printf '%s\n' "$(_sk_posix_ver_pre_cmp "$_sp_vc_pre_a" "$_sp_vc_pre_b")"
  return 0
}

# ver_gt A B —— A > B 吗
ver_gt() {
  _sp_vg=$(ver_cmp "$1" "$2") || return $?
  [ "$_sp_vg" = "1" ]
}

# ver_lt A B —— A < B 吗
ver_lt() {
  _sp_vl=$(ver_cmp "$1" "$2") || return $?
  [ "$_sp_vl" = "-1" ]
}

# ver_eq A B —— A == B 吗
ver_eq() {
  _sp_ve=$(ver_cmp "$1" "$2") || return $?
  [ "$_sp_ve" = "0" ]
}

# ---- 单实例锁 ----

# _sk_posix_lock_path NAME —— 锁的路径
_sk_posix_lock_path() {
  printf '%s/shellkit-%s.lock\n' "${SHELLKIT_LOCK_DIR:-${TMPDIR:-/tmp}}" "${1:-}"
}

# lock_acquire NAME [TIMEOUT] —— 拿锁（拿到即进清理栈）
lock_acquire() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    log_error "invalid lock name"
    return 2
  fi
  case "$1" in
    . | .. | *[!A-Za-z0-9_.-]*)
      log_error "invalid lock name: $1"
      return 2
      ;;
  esac
  _sp_lk_path=$(_sk_posix_lock_path "$1")
  _sp_lk_wait=0
  if [ "$#" -ge 2 ]; then
    _sp_lk_wait=$2
  fi
  _sp_lk_tries=0
  _sp_lk_stale=0
  while :; do
    if mkdir "$_sp_lk_path" 2>/dev/null; then
      printf '%s\n' "$$" >"$_sp_lk_path/pid" 2>/dev/null || true
      trap_push "lock_release $1"
      trap_install
      return 0
    fi
    # mkdir 失败有两种原因，必须分开（#172）：
    #   a) 锁目录已经存在 ⇒ 真的有人在持锁；
    #   b) 建不出来（父路径不存在 / 权限不足 / 父级不是目录）
    #      ⇒ **不是**「有人在持锁」⇒ 再重试多少次都没用。
    # 原来这两种都落进「回收僵尸锁」分支 ⇒ mkdir 永远失败 ⇒
    # rm -rf + sleep 1 无限循环 ⇒ **零输出**（连错都没报）⇒
    # 设备侧脚本静默挂死。
    if [ ! -d "$_sp_lk_path" ]; then
      log_error "cannot create the lock directory: $_sp_lk_path"
      return 3
    fi
    _sp_lk_pid=$(cat "$_sp_lk_path/pid" 2>/dev/null || true)
    if [ -n "$_sp_lk_pid" ] && kill -0 "$_sp_lk_pid" 2>/dev/null; then
      log_error "another instance is running: $1 ($_sp_lk_pid)"
      return 1
    fi
    # 僵尸锁：持有者已经没了 ⇒ 回收（但只回收有限次）
    if [ "$_sp_lk_stale" -lt 3 ]; then
      _sp_lk_stale=$((_sp_lk_stale + 1))
      rm -rf "$_sp_lk_path" 2>/dev/null || true
      continue
    fi
    if [ "$_sp_lk_wait" -gt 0 ] && [ "$_sp_lk_tries" -ge "$_sp_lk_wait" ]; then
      log_error "another instance is running: $1"
      return 1
    fi
    _sp_lk_tries=$((_sp_lk_tries + 1))
    sleep 1
  done
}

# lock_release NAME —— 放锁
lock_release() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    return 2
  fi
  _sp_lr_path=$(_sk_posix_lock_path "$1")
  if [ ! -d "$_sp_lr_path" ]; then
    # 锁已经不在了 ⇒ 但清理栈里可能还挂着一条 release ⇒ 照样摘掉，
    # 否则退出时它还会再跑一次（那时锁可能已经被别人拿到了）。
    _sk_posix_trap_forget "lock_release $1"
    return 0
  fi
  # 只删**自己持有**的锁（#171）：
  # 原来无条件 rm -rf ⇒ 手动释放后锁被别人拿到 ⇒ 退出清理栈再跑一次
  # release ⇒ 把**别人**的锁删掉 ⇒ 两边都能进临界区 ⇒ 互斥静默失效。
  _sp_lr_pid=$(cat "$_sp_lr_path/pid" 2>/dev/null || true)
  if [ -n "$_sp_lr_pid" ] && [ "$_sp_lr_pid" != "$$" ]; then
    log_error "the lock is held by another process: $1 (pid $_sp_lr_pid)"
    return 3
  fi
  rm -rf "$_sp_lr_path" 2>/dev/null || true
  # 告诉清理栈「这条已经手工做过了」⇒ 退出时不要再跑。
  _sk_posix_trap_forget "lock_release $1"
  return 0
}

# ---- 机器可读状态 ----

# status_is_machine —— 现在是机器模式吗
status_is_machine() {
  [ "${SHELLKIT_STATUS_MODE:-human}" = "machine" ]
}

# status_state_valid STATE —— 状态码合法吗
status_state_valid() {
  case "${1:-}" in
    not_installed | installed | installed:running | installed:stopped | configured | not_configured | n/a)
      return 0
      ;;
  esac
  return 1
}

# status_emit STATE HUMAN_MSG —— 输出状态
status_emit() {
  # 与主库同一口径：state 与 human 两个参数，缺参不报错（主库退 0），
  # human 文案用 %b 打印（解释 \n \t 这类转义）。曾用 %s ⇒ 转义被当字面量。
  _sp_se_state=${1:-}
  _sp_se_human=${2:-}
  if status_is_machine; then
    printf 'STATE=%s\n' "$_sp_se_state"
  else
    printf '%b\n' "$_sp_se_human"
  fi
  return 0
}

# status_version VERSION —— 机器模式下输出 VERSION 行
status_version() {
  if status_is_machine; then
    printf 'VERSION=%s\n' "${1:-}"
  fi
  return 0
}

# status_extra KEY=VALUE —— 机器模式下输出 EXTRA 行
status_extra() {
  if status_is_machine; then
    printf 'EXTRA=%s\n' "${1:-}"
  fi
  return 0
}

# ---- 进程与看门狗（设备侧那一层）----
#
# 这一层与主库的 proc_* **同名同语义**（返回码一致）：
# 主库那一份靠 bash 的作业控制（set -m）让后台任务自带进程组，
# 设备侧的 busybox ash 上没有作业控制 ⇒ 进程组得靠 setsid 拿。
#
# 三条**实测**出来的约束（busybox 1.36 容器里逐条验过，不是推测）：
#
#   1. 整组杀不能带 --：
#      busybox 与 dash 都把 -- 当成 pid（busybox 报 "invalid number '--'"，
#      dash 报 "Illegal number: -"）⇒ 必须用 kill -TERM -PGID（负号紧跟数字）。
#      而 bash 只认带 -- 的写法（把 -PGID 当成信号名）⇒ 两种都试。
#   2. busybox 的 ps 不认 -p（"ps: invalid option -- 'p'"），也不认 stat=
#      的表头抑制 ⇒ 状态与进程组都从 /proc/<pid>/stat 取，ps 只当兜底。
#   3. busybox 的 setsid 在非交互 shell 里**不 fork**（父进程拿到的 $! 就是
#      最终那条命令的 pid）；但「已经是组长」时它会 fork ⇒
#      pid 让**子进程自己写**（exec 不改 pid ⇒ 写的必然是真正那条命令）。
#
# 与主库同名 ⇒ 两份**不要同时加载**：bash 后定义覆盖先定义，
# 同时加载时后加载的那份会顶掉先加载的那份（语义一致，差别只在能不能拿到
# 进程组）。按需只加载一份。

# _sk_posix_proc_dir_trusted DIR —— 这个已经存在的目录能不能当运行时目录
#
#   只看「不是软链」不够：/tmp 是共享目录，攻击者可以先把目录建好（自己所有、777）
#   ⇒ 我们 mkdir -p 对已存在的目录什么也不做 ⇒ pid 文件落在别人的目录里 ⇒
#   他能改写内容（-1、别人的 pid）⇒ proc_stop 照单执行。
#   判据：所有者是当前用户、组与其他人都不可写（只读放行：755 是 mkdir -p 的默认）。
#
#   用 ls -ldn 而不是 stat：stat 不是 POSIX 命令（设备侧 busybox 不一定有）；
#   -n = 数字 uid/gid，不查用户名。只取前两个字段（权限位 / 数字 uid），
#   目录名里有空格或通配符都不影响它们。
_sk_posix_proc_dir_trusted() {
  _sp_pdt_d="${1:-}"
  _sp_pdt_uid=$(id -u 2>/dev/null) || return 1
  [ -n "$_sp_pdt_uid" ] || return 1
  # shellcheck disable=SC2012 # find 给不出「所有者 + 权限位」的可移植口径
  # （GNU 的 -printf 不是 POSIX / busybox 都有；ls -ldn 是唯一可移植读法，
  #  且这里只取前两个字段 —— 目录名里有空格、通配符都不参与解析）
  _sp_pdt_meta=$(ls -ldn "$_sp_pdt_d" 2>/dev/null | awk '{ print $1 " " $3; exit }')
  [ -n "$_sp_pdt_meta" ] || return 1
  _sp_pdt_perm=${_sp_pdt_meta%% *}
  _sp_pdt_owner=${_sp_pdt_meta#* }
  # 至少 10 位（macOS 的 ls 会在权限位后加 @/+ 表示扩展属性/ACL，不能要求正好 10 位）
  case "$_sp_pdt_perm" in
    ??????????*) ;;
    *) return 1 ;;
  esac
  # -n 被忽略（有些精简 ls）时第三列是用户名 ⇒ 两种写法都认，取不到就拒
  [ "$_sp_pdt_owner" = "$_sp_pdt_uid" ] || [ "$_sp_pdt_owner" = "$(id -un 2>/dev/null)" ] || return 1
  # 权限位是 d rwx rwx rwx：第 6 位是组写位，第 9 位是其他人写位
  _sp_pdt_rest=${_sp_pdt_perm#?????}
  case "$_sp_pdt_rest" in w*) return 1 ;; esac
  _sp_pdt_rest=${_sp_pdt_perm#????????}
  case "$_sp_pdt_rest" in w*) return 1 ;; esac
  return 0
}

# _sk_posix_proc_dir —— 运行时目录（pid 文件与日志都在这儿）
_sk_posix_proc_dir() {
  _sp_pd_dir="${SHELLKIT_PROC_DIR:-}"
  if [ -z "$_sp_pd_dir" ]; then
    _sp_pd_dir="${TMPDIR:-/tmp}/shellkit-proc-$(id -u 2>/dev/null || printf '0')"
  fi
  if [ -L "$_sp_pd_dir" ]; then
    log_error "refusing to use a symlinked runtime directory: $_sp_pd_dir"
    return 3
  fi
  if [ ! -d "$_sp_pd_dir" ]; then
    mkdir -p "$_sp_pd_dir" 2>/dev/null || {
      log_error "cannot create the runtime directory: $_sp_pd_dir"
      return 3
    }
    chmod 700 "$_sp_pd_dir" 2>/dev/null || true
  fi
  # 「建得出来」不等于「可以信任」：目录可能本来就存在（别人建的）；
  # 建完也要验 —— 建与验之间被抢先落一个同名目录，就是同一个洞。
  if ! _sk_posix_proc_dir_trusted "$_sp_pd_dir"; then
    log_error "refusing to use an unsafe runtime directory (must be owned by the current user and not writable by other users): $_sp_pd_dir"
    return 3
  fi
  printf '%s' "$_sp_pd_dir"
}

# _sk_posix_proc_valid_name NAME —— 名字能不能当文件名的组成部分
#   名字会变成路径（<name>.pid）⇒ 带 / 或 .. 的名字能写到目录之外。
_sk_posix_proc_valid_name() {
  case "${1:-}" in
    '' | . | ..) return 1 ;;
    *[!A-Za-z0-9._-]*) return 1 ;;
  esac
  return 0
}

# _sk_posix_proc_valid_pid PID —— pid 文件里的内容能不能当 pid 用（只认正整数）
#
#   pid 文件是磁盘上的状态：kill -0 -1 会成功（发给当前用户所有进程）
#   ⇒ 「-1」会被判成「进程还活着」；随后 kill -TERM -1 会打掉调用方
#   自己的所有进程。0（整个进程组）、带空格、空串同理，一律不当 pid 用。
_sk_posix_proc_valid_pid() {
  case "${1:-}" in
    '' | *[!0-9]*) return 1 ;;
    0*) return 1 ;;
  esac
  return 0
}

# _sk_posix_sleep_frac SECONDS —— 小数秒的 sleep
#   精简系统的 sleep 可能只认整数秒 ⇒ 先探一次，不行就退化成 1 秒。
_SK_POSIX_FRACT_SLEEP=unknown
_sk_posix_sleep_frac() {
  if [ "$_SK_POSIX_FRACT_SLEEP" = "unknown" ]; then
    if sleep 0.05 2>/dev/null; then
      _SK_POSIX_FRACT_SLEEP=yes
    else
      _SK_POSIX_FRACT_SLEEP=no
    fi
  fi
  if [ "$_SK_POSIX_FRACT_SLEEP" = "yes" ]; then
    sleep "${1:-1}"
  else
    sleep 1
  fi
}

# _sk_posix_proc_stat_fields PID —— /proc/<pid>/stat 里我们要的那几段
#
# 格式：pid (comm) state ppid pgrp session …
# comm 里可能有空格与括号 ⇒ 只能从**最后一个右括号**之后开始切。
# shellcheck disable=SC2086
_sk_posix_proc_stat_fields() {
  _sp_sf_pid="${1:-}"
  [ -n "$_sp_sf_pid" ] || return 1
  [ -r "/proc/$_sp_sf_pid/stat" ] || return 1
  _sp_sf_rest=$(sed 's/^.*) //' "/proc/$_sp_sf_pid/stat" 2>/dev/null || true)
  # shellcheck disable=SC2086
  set -- $_sp_sf_rest
  # $1=state $2=ppid $3=pgrp $4=session
  [ "$#" -ge 3 ] || return 1
  printf '%s %s %s' "${1:-}" "${2:-}" "${3:-}"
  return 0
}

# _sk_posix_proc_state PID —— 这个进程的状态字符（S / R / Z …）
#
# 查不到就返回 1（调用方按「查不到状态」处理：判据变粗，但绝不误杀）。
_sk_posix_proc_state() {
  _sp_st_pid="${1:-}"
  [ -n "$_sp_st_pid" ] || return 1
  _sp_st_fields=$(_sk_posix_proc_stat_fields "$_sp_st_pid") || _sp_st_fields=""
  if [ -n "$_sp_st_fields" ]; then
    # shellcheck disable=SC2086
    set -- $_sp_st_fields
    printf '%s' "${1:-}"
    return 0
  fi
  # 兜底：ps 的最后一行（busybox 会先打一行表头，表头不是状态）
  _sp_st_stat=$(ps -o stat= -p "$_sp_st_pid" 2>/dev/null | tail -n 1 | tr -d '[:space:]' || true)
  [ -n "$_sp_st_stat" ] || return 1
  printf '%s' "$_sp_st_stat"
  return 0
}

# _sk_posix_proc_state_is_dead STATE —— 这个状态算不算「已经没了」
#
# 僵尸（Z）与正在消亡（X）都算没了：它们还在进程表里，但 kill -0 对它们
# **仍然成功** ⇒ 只用 kill -0 判活会把僵尸当成活进程 ⇒ pid 文件永远清不掉、
# 看门狗永远以为进程还在（手写看门狗最常见的坑）。
_sk_posix_proc_state_is_dead() {
  case "${1:-}" in
    Z* | X*) return 0 ;;
  esac
  return 1
}

# _sk_posix_proc_alive PID —— 这个 pid 上还有活进程吗
#   查不到状态时退化成 kill -0（判据变粗：僵尸会被当成活着，pid 文件不会自动清）。
_sk_posix_proc_alive() {
  _sp_pa_pid="${1:-}"
  # 先判内容再问内核：kill -0 对 -1 / 0 这种「不是 pid 的 pid」也会成功
  _sk_posix_proc_valid_pid "$_sp_pa_pid" || return 1
  kill -0 "$_sp_pa_pid" 2>/dev/null || return 1
  _sp_pa_state=$(_sk_posix_proc_state "$_sp_pa_pid") || _sp_pa_state=""
  if [ -n "$_sp_pa_state" ] && _sk_posix_proc_state_is_dead "$_sp_pa_state"; then
    return 1
  fi
  return 0
}

# _sk_posix_proc_start_token PID —— 这个 pid 的启动标识（用来识别 pid 复用）
#
#   pid 会被复用：pid 文件里那个数字对应的进程死了之后，同一个 pid 可能落到
#   别的进程上 ⇒ 只凭数字就 kill 会打到无关进程上。
#     Linux     —— /proc/<pid>/stat 去掉 pid 与 comm 之后的第 20 段（启动滴答数）；
#     BSD/macOS —— ps -o lstart=（LC_ALL=C 钉死措辞、TZ=UTC 钉住时区：
#                  调用方中途改 TZ 不会让同一进程算出两个 token）。
#   取不到返回 1 ⇒ 调用方退化成「只凭 pid」（老行为）。
_sk_posix_proc_start_token() {
  _sp_tok_pid="${1:-}"
  _sk_posix_proc_valid_pid "$_sp_tok_pid" || return 1
  _sp_tok_rest=$(sed 's/^.*) //' "/proc/$_sp_tok_pid/stat" 2>/dev/null || true)
  if [ -n "$_sp_tok_rest" ]; then
    # shellcheck disable=SC2086
    set -- $_sp_tok_rest
    if [ "$#" -ge 20 ]; then
      printf 'lin:%s' "${20}"
      return 0
    fi
  fi
  _sp_tok_rest=$(LC_ALL=C TZ=UTC ps -o lstart= -p "$_sp_tok_pid" 2>/dev/null | tail -n 1 | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
  [ -n "$_sp_tok_rest" ] || return 1
  printf 'ps:%s' "$_sp_tok_rest"
}

# _sk_posix_proc_identity_ok DIR NAME PID —— pid 文件里那个 pid 还是当初那一个进程吗
#
#   身份文件不存在（老版本起的进程）或读不出启动标识 ⇒ 判不了 ⇒ 放行（老行为）；
#   判得了就必须逐字相同，不同就是 pid 被复用 ⇒ 调用方不许 kill。
_sk_posix_proc_identity_ok() {
  _sp_ido_dir="${1:-}"
  _sp_ido_name="${2:-}"
  _sp_ido_pid="${3:-}"
  _sp_ido_rec=$(cat "$_sp_ido_dir/$_sp_ido_name.start" 2>/dev/null || true)
  [ -n "$_sp_ido_rec" ] || return 0
  _sp_ido_cur=$(_sk_posix_proc_start_token "$_sp_ido_pid") || return 0
  [ "$_sp_ido_rec" = "$_sp_ido_cur" ]
}

# _sk_posix_proc_pgid PID —— 这个进程的进程组 id
_sk_posix_proc_pgid() {
  _sp_pg_pid="${1:-}"
  [ -n "$_sp_pg_pid" ] || return 1
  _sp_pg_fields=$(_sk_posix_proc_stat_fields "$_sp_pg_pid") || _sp_pg_fields=""
  if [ -n "$_sp_pg_fields" ]; then
    # shellcheck disable=SC2086
    set -- $_sp_pg_fields
    printf '%s' "${3:-}"
    return 0
  fi
  _sp_pg_out=$(ps -o pgid= -p "$_sp_pg_pid" 2>/dev/null | tr -d '[:space:]' || true)
  [ -n "$_sp_pg_out" ] || return 1
  printf '%s' "$_sp_pg_out"
  return 0
}

# _sk_posix_proc_self_pgid —— 调用方自己所在的进程组
_sk_posix_proc_self_pgid() {
  _sk_posix_proc_pgid "$$"
}

# _sk_posix_proc_group_of PID —— 这个进程能不能「整组停」
#
# 判据只有这一处（别在别处再写一遍）：
#   目标自己就是组长（pgid == pid）**且**那个组不是调用方自己的组。
# 少一条的后果：
#   - 不查 pgid == pid ⇒ 可能打到别人的组；
#   - 不查 pgid != 自己的组 ⇒ **自杀**：脚本被自己组的信号打死，
#     退出码 143，看着像「被信号停掉」，其实是我们自己动的手。
_sk_posix_proc_group_of() {
  _sp_go_pid="${1:-}"
  [ -n "$_sp_go_pid" ] || return 1
  _sp_go_pgid=$(_sk_posix_proc_pgid "$_sp_go_pid") || return 1
  [ "$_sp_go_pgid" = "$_sp_go_pid" ] || return 1
  _sp_go_self=$(_sk_posix_proc_self_pgid) || return 1
  [ -n "$_sp_go_self" ] || return 1
  [ "$_sp_go_pgid" != "$_sp_go_self" ] || return 1
  printf '%s' "$_sp_go_pgid"
  return 0
}

# _sk_posix_proc_group_pids PGID —— 这个组里还有哪些 pid
#
# 扫 /proc 而不是问 ps：busybox 的 ps 不认 -p，输出格式也不可控。
_sk_posix_proc_group_pids() {
  _sp_gp_pgid="${1:-}"
  [ -n "$_sp_gp_pgid" ] || return 0
  awk -v g="$_sp_gp_pgid" '
    {
      line = $0
      last = 0
      while (match(line, /\)[ \t]/)) {
        last = RSTART
        line = substr(line, RSTART + 1)
      }
      if (last == 0) next
      rest = substr($0, last + 2)
      n = split(rest, f, /[ \t]+/)
      if (n < 3) next
      if (f[3] != g) next
      pid = $1
      sub(/^[ \t]+/, "", pid)
      print pid
    }
  ' /proc/[0-9]*/stat 2>/dev/null || true
  return 0
}

# _sk_posix_proc_group_busy PGID —— 这个组里还有活着的进程吗（僵尸不算）
_sk_posix_proc_group_busy() {
  _sp_gb_pgid="${1:-}"
  [ -n "$_sp_gb_pgid" ] || return 1
  _sp_gb_pids=$(_sk_posix_proc_group_pids "$_sp_gb_pgid")
  for _sp_gb_pid in $_sp_gb_pids; do
    if _sk_posix_proc_alive "$_sp_gb_pid"; then
      return 0
    fi
  done
  return 1
}

# _sk_posix_kill_group SIGNAL PGID —— 整组停
#
# ⚠ 信号名**必须带前导 -**（kill -TERM，不是 kill TERM）：
#   busybox 的 kill 认不带横杠的信号名（把 "TERM" 当信号），
#   而 dash 与 bash 会把它当成**一个 pid** ⇒ "TERM: Illegal number"
#   ⇒ 整组杀根本没发生 ⇒ 进程停不掉（退出码 3）。
#   同一份代码在三种 shell 上三种结果，而且**只在有 setsid 的机器上**
#   才走到这条路（macOS 没有 setsid ⇒ 走「只停主进程」的降级 ⇒ 看不出来）。
#
# 两种 pid 写法都试（实测）：
#   kill -TERM -- -1234  —— bash 认；busybox 报 "invalid number '--'"，
#                           dash 报 "Illegal number: -"
#   kill -TERM -1234     —— busybox / dash / bash 都认（负 pid = 进程组）
_sk_posix_kill_group() {
  _sp_kg_sig="${1:-TERM}"
  _sp_kg_pgid="${2:-}"
  [ -n "$_sp_kg_pgid" ] || return 1
  kill "-$_sp_kg_sig" -- "-$_sp_kg_pgid" 2>/dev/null && return 0
  kill "-$_sp_kg_sig" "-$_sp_kg_pgid" 2>/dev/null && return 0
  return 1
}

# _sk_posix_proc_spawn PIDFILE LOGFILE COMMAND... —— 引导一个后台进程
#
# pid 由**子进程自己写**（而不是父进程拿 $!）：setsid 在「已经是组长」时会
# fork ⇒ 那时 $! 是 setsid 的 pid，不是真正那条命令的 pid ⇒ 父进程记下来的
# pid 指向一个马上就退出的进程 ⇒ 探活永远失败、pid 文件永远清不掉。
# 子进程写的是 exec 之后那条命令的 pid（exec 不改 pid）⇒ 一定是它。
#
# 脱离终端三级退化（按可用性）：
#   setsid —— 有就优先：顺便给一个新会话与新进程组 ⇒ 整组停止才做得到；
#   nohup  —— 只解决 SIGHUP，没有新进程组 ⇒ 整组停止退化成只停主进程；
#   子 shell 里 trap '' HUP 再 exec —— 都没有时的兜底
#            （被忽略的信号跨 exec 继承 ⇒ 子进程不会因终端关闭而收到 SIGHUP）。
_sk_posix_proc_spawn() {
  _sp_sp_pidfile="${1:-}"
  _sp_sp_logfile="${2:-}"
  shift 2
  # shellcheck disable=SC2016
  _sp_sp_boot='printf "%s\n" "$$" > "$1.tmp" && mv -f "$1.tmp" "$1"; shift; exec "$@"'
  if command -v setsid >/dev/null 2>&1; then
    setsid sh -c "$_sp_sp_boot" sk "$_sp_sp_pidfile" "$@" >>"$_sp_sp_logfile" 2>&1 </dev/null &
  elif command -v nohup >/dev/null 2>&1; then
    nohup sh -c "$_sp_sp_boot" sk "$_sp_sp_pidfile" "$@" >>"$_sp_sp_logfile" 2>&1 </dev/null &
  else
    (
      trap '' HUP
      exec sh -c "$_sp_sp_boot" sk "$_sp_sp_pidfile" "$@"
    ) >>"$_sp_sp_logfile" 2>&1 </dev/null &
  fi
  return 0
}

# proc_start NAME COMMAND... —— 后台拉起一个进程
#
# 脱离终端、记 pid 文件（子进程自己写）、日志**追加**（不截断 ——
# 截断会把上次的现场抹掉，出事时没得查）。
#
# 退出码：0 成功 / 1 拉起失败 / 2 用法错 / 3 前置条件不满足
proc_start() {
  if [ "$#" -lt 2 ]; then
    log_error "usage: proc_start NAME COMMAND..."
    return 2
  fi
  _sp_s_name="$1"
  shift
  if ! _sk_posix_proc_valid_name "$_sp_s_name"; then
    log_error "invalid process name: $_sp_s_name"
    return 2
  fi
  if ! command -v "${1:-}" >/dev/null 2>&1; then
    log_error "the command does not exist: ${1:-}"
    return 3
  fi
  _sp_s_dir=$(_sk_posix_proc_dir) || return 3
  _sp_s_pidfile="$_sp_s_dir/$_sp_s_name.pid"
  _sp_s_idfile="$_sp_s_dir/$_sp_s_name.start"
  _sp_s_logfile="$_sp_s_dir/$_sp_s_name.log"
  if [ -L "$_sp_s_pidfile" ]; then
    log_error "refusing to write through a symlink: $_sp_s_pidfile"
    return 3
  fi
  # 已经在跑 ⇒ 不再拉第二份（两份进程抢同一个端口）
  if [ -f "$_sp_s_pidfile" ]; then
    _sp_s_old=$(cat "$_sp_s_pidfile" 2>/dev/null || true)
    # 「还活着」还不够：那个 pid 可能已经被别人复用了 —— 复用后 kill 会打到无关进程
    if _sk_posix_proc_alive "$_sp_s_old" &&
      _sk_posix_proc_identity_ok "$_sp_s_dir" "$_sp_s_name" "$_sp_s_old"; then
      log_error "the process is already running: $_sp_s_name ($_sp_s_old)"
      return 3
    fi
    # 僵尸 pid 文件 / 复用后的旧 pid：清掉，否则下次 start 会误判「已经在跑」
    rm -f "$_sp_s_pidfile" "$_sp_s_idfile" 2>/dev/null || true
  fi
  _sk_posix_proc_spawn "$_sp_s_pidfile" "$_sp_s_logfile" "$@" || return 1
  # 等 pid 文件落地（子进程写的）：最多 5 秒
  _sp_s_wait=0
  while [ "$_sp_s_wait" -lt 50 ]; do
    if [ -s "$_sp_s_pidfile" ]; then
      break
    fi
    _sk_posix_sleep_frac 0.1
    _sp_s_wait=$((_sp_s_wait + 1))
  done
  _sp_s_pid=$(cat "$_sp_s_pidfile" 2>/dev/null || true)
  case "$_sp_s_pid" in
    '' | *[!0-9]*)
      rm -f "$_sp_s_pidfile" "$_sp_s_idfile" 2>/dev/null || true
      log_error "the process did not report its pid: $_sp_s_name"
      return 1
      ;;
  esac
  # 启动标识在**判活之前**取：之后进程可能被系统回收、pid 被复用
  _sp_s_token=$(_sk_posix_proc_start_token "$_sp_s_pid") || _sp_s_token=""
  if [ -n "$_sp_s_token" ]; then
    if ! printf '%s\n' "$_sp_s_token" >"$_sp_s_idfile.tmp" 2>/dev/null ||
      ! mv -f "$_sp_s_idfile.tmp" "$_sp_s_idfile" 2>/dev/null; then
      rm -f "$_sp_s_idfile.tmp" 2>/dev/null || true
      log_warn "cannot record the process start time; the pid is the only identity: $_sp_s_name"
    fi
  else
    rm -f "$_sp_s_idfile" 2>/dev/null || true
  fi
  # 拉起来就退出（命令本身有问题：不存在、参数错、立刻崩）⇒ 明确报错
  _sk_posix_sleep_frac 0.3
  if ! _sk_posix_proc_alive "$_sp_s_pid"; then
    # 整组清掉：命令自己起来就崩，但它可能已经派生了子进程 ——
    # 只杀主进程会留下孤儿（端口还占着，正是这一层要根治的坑）
    _sp_s_pgid=$(_sk_posix_proc_group_of "$_sp_s_pid") || _sp_s_pgid=""
    if [ -n "$_sp_s_pgid" ]; then
      _sk_posix_kill_group TERM "$_sp_s_pgid" || kill -TERM "$_sp_s_pid" 2>/dev/null || true
    else
      kill -TERM "$_sp_s_pid" 2>/dev/null || true
    fi
    rm -f "$_sp_s_pidfile" "$_sp_s_idfile" 2>/dev/null || true
    log_error "the process exited immediately: $_sp_s_name (see $_sp_s_logfile)"
    return 1
  fi
  return 0
}

# proc_stop NAME —— 停掉那个进程（能整组停就整组停）
#
# 只 kill 主进程 ⇒ 子进程残留、端口还占着 —— 这是手写最常见的坑。
# 这里先给整组 TERM，留收尾的时间；还在就 KILL 整组。
#
# 拿不到进程组时**明确退化成只杀主进程**（宁可留子进程，也不能自杀 ——
# kill 打到自己的组上会静默自杀，退出码 143）。
#
# 退出码：0 已停 / 2 用法错 / 3 停不掉
proc_stop() {
  if [ "$#" -lt 1 ]; then
    log_error "usage: proc_stop NAME"
    return 2
  fi
  _sp_st_name="$1"
  if ! _sk_posix_proc_valid_name "$_sp_st_name"; then
    log_error "invalid process name: $_sp_st_name"
    return 2
  fi
  _sp_st_dir=$(_sk_posix_proc_dir) || return 3
  _sp_st_pidfile="$_sp_st_dir/$_sp_st_name.pid"
  _sp_st_idfile="$_sp_st_dir/$_sp_st_name.start"
  # 没有 pid 文件 ⇒ 没在跑（停一个没跑的东西是成功，不是错误）
  [ -f "$_sp_st_pidfile" ] || return 0
  _sp_st_pid=$(cat "$_sp_st_pidfile" 2>/dev/null || true)
  # 文件的**内容**不可信：不是正整数就当没有（kill -0 -1 会成功 ⇒ 判成「活着」）
  if ! _sk_posix_proc_valid_pid "$_sp_st_pid"; then
    log_warn "the pid file does not contain a valid pid; removing it: $_sp_st_pidfile"
    rm -f "$_sp_st_pidfile" "$_sp_st_idfile" 2>/dev/null || true
    return 0
  fi
  # 是正整数也还不够：那个 pid 可能已经被别的进程复用
  if ! _sk_posix_proc_identity_ok "$_sp_st_dir" "$_sp_st_name" "$_sp_st_pid"; then
    log_warn "the recorded pid now belongs to another process; not stopping it: $_sp_st_name ($_sp_st_pid)"
    rm -f "$_sp_st_pidfile" "$_sp_st_idfile" 2>/dev/null || true
    return 0
  fi
  if ! _sk_posix_proc_alive "$_sp_st_pid"; then
    rm -f "$_sp_st_pidfile" "$_sp_st_idfile" 2>/dev/null || true
    return 0
  fi
  _sp_st_pgid=$(_sk_posix_proc_group_of "$_sp_st_pid") || _sp_st_pgid=""
  if [ -n "$_sp_st_pgid" ]; then
    _sk_posix_kill_group TERM "$_sp_st_pgid" || kill -TERM "$_sp_st_pid" 2>/dev/null || true
  else
    kill -TERM "$_sp_st_pid" 2>/dev/null || true
  fi
  # 等它收尾（最多 10 秒）：主进程没了还不够 —— 组里可能还有子进程在跑
  _sp_st_i=0
  while [ "$_sp_st_i" -lt 100 ]; do
    _sp_st_alive=0
    _sk_posix_proc_alive "$_sp_st_pid" && _sp_st_alive=1
    if [ "$_sp_st_alive" = "0" ] && [ -n "$_sp_st_pgid" ] && _sk_posix_proc_group_busy "$_sp_st_pgid"; then
      _sp_st_alive=1
    fi
    [ "$_sp_st_alive" = "0" ] && break
    _sk_posix_sleep_frac 0.1
    _sp_st_i=$((_sp_st_i + 1))
  done
  _sp_st_alive=0
  _sk_posix_proc_alive "$_sp_st_pid" && _sp_st_alive=1
  if [ "$_sp_st_alive" = "0" ] && [ -n "$_sp_st_pgid" ] && _sk_posix_proc_group_busy "$_sp_st_pgid"; then
    _sp_st_alive=1
  fi
  if [ "$_sp_st_alive" = "1" ]; then
    if [ -n "$_sp_st_pgid" ]; then
      _sk_posix_kill_group KILL "$_sp_st_pgid" || kill -KILL "$_sp_st_pid" 2>/dev/null || true
    else
      kill -KILL "$_sp_st_pid" 2>/dev/null || true
    fi
    # KILL 之后再看一眼：还在就如实报停不掉（退出码 3），别假装成功
    _sp_st_i=0
    while [ "$_sp_st_i" -lt 20 ]; do
      _sp_st_alive=0
      _sk_posix_proc_alive "$_sp_st_pid" && _sp_st_alive=1
      if [ "$_sp_st_alive" = "0" ] && [ -n "$_sp_st_pgid" ] && _sk_posix_proc_group_busy "$_sp_st_pgid"; then
        _sp_st_alive=1
      fi
      [ "$_sp_st_alive" = "0" ] && break
      _sk_posix_sleep_frac 0.1
      _sp_st_i=$((_sp_st_i + 1))
    done
    if [ "$_sp_st_alive" = "1" ]; then
      log_error "cannot stop the process: $_sp_st_name ($_sp_st_pid)"
      return 3
    fi
  fi
  rm -f "$_sp_st_pidfile" "$_sp_st_idfile" 2>/dev/null || true
  return 0
}

# proc_is_running NAME —— 探活
#
# 僵尸 pid 文件会被清掉：文件还在、进程早没了 —— 手写看门狗最常见的另一种坑
#（探活永远失败，但没人清理，重启就一直起不来）。
#
# 退出码：0 在跑 / 1 没在跑（僵尸 pid 文件会被清掉）/ 2 用法错 / 3 目录不可用
proc_is_running() {
  if [ "$#" -lt 1 ]; then
    log_error "usage: proc_is_running NAME"
    return 2
  fi
  _sp_ir_name="$1"
  if ! _sk_posix_proc_valid_name "$_sp_ir_name"; then
    log_error "invalid process name: $_sp_ir_name"
    return 2
  fi
  _sp_ir_dir=$(_sk_posix_proc_dir) || return 3
  _sp_ir_pidfile="$_sp_ir_dir/$_sp_ir_name.pid"
  _sp_ir_idfile="$_sp_ir_dir/$_sp_ir_name.start"
  [ -f "$_sp_ir_pidfile" ] || return 1
  _sp_ir_pid=$(cat "$_sp_ir_pidfile" 2>/dev/null || true)
  # 内容不是正整数 / pid 已被复用 ⇒ 都不是「我们的进程还在跑」
  if ! _sk_posix_proc_valid_pid "$_sp_ir_pid" ||
    ! _sk_posix_proc_identity_ok "$_sp_ir_dir" "$_sp_ir_name" "$_sp_ir_pid"; then
    rm -f "$_sp_ir_pidfile" "$_sp_ir_idfile" 2>/dev/null || true
    return 1
  fi
  if _sk_posix_proc_alive "$_sp_ir_pid"; then
    return 0
  fi
  rm -f "$_sp_ir_pidfile" "$_sp_ir_idfile" 2>/dev/null || true
  return 1
}

# proc_watchdog [--interval SEC] [--max-backoff SEC] [--max-restarts N] NAME COMMAND...
#
# 看门狗：进程挂了拉起来，带退避。
# 退避：连续失败时按 1→2→4… 翻倍（上限 --max-backoff）——
# 没有退避的重启是**风暴**：进程起来就崩 ⇒ 无限循环重启，把机器打满。
# 进程连续活过几个周期 ⇒ 退避归零。
# --max-restarts N：连续 N 次拉起失败就放弃并返回非 0（0 = 不限）。
#
# 退出码：0 被信号停掉 / 1 放弃 / 2 用法错
proc_watchdog() {
  _sp_w_interval=5
  _sp_w_backoff_max=60
  _sp_w_restarts=0
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --interval)
        shift
        _sp_w_interval="${1:-}"
        ;;
      --max-backoff)
        shift
        _sp_w_backoff_max="${1:-}"
        ;;
      --max-restarts)
        shift
        _sp_w_restarts="${1:-}"
        ;;
      -h | --help)
        printf '%s\n' "Usage: proc_watchdog [--interval SEC] [--max-backoff SEC] [--max-restarts N] NAME COMMAND..."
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
  if [ "$#" -lt 2 ]; then
    log_error "usage: proc_watchdog [options] NAME COMMAND..."
    return 2
  fi
  _sp_w_name="$1"
  shift
  if ! _sk_posix_proc_valid_name "$_sp_w_name"; then
    log_error "invalid process name: $_sp_w_name"
    return 2
  fi
  case "$_sp_w_interval" in
    '' | *[!0-9]*)
      log_error "invalid interval: $_sp_w_interval"
      return 2
      ;;
  esac
  case "$_sp_w_backoff_max" in
    '' | *[!0-9]*)
      log_error "invalid backoff: $_sp_w_backoff_max"
      return 2
      ;;
  esac
  case "$_sp_w_restarts" in
    '' | *[!0-9]*)
      log_error "invalid restart limit: $_sp_w_restarts"
      return 2
      ;;
  esac
  # 0 秒间隔是热循环（100% CPU），0 秒退避是重启风暴 —— 两个都不接受
  if [ "$_sp_w_interval" -lt 1 ]; then
    log_error "invalid interval: $_sp_w_interval"
    return 2
  fi
  if [ "$_sp_w_backoff_max" -lt 1 ]; then
    log_error "invalid backoff: $_sp_w_backoff_max"
    return 2
  fi
  _sp_w_backoff=1
  _sp_w_consec=0
  _sp_w_up=0
  _sp_w_rc=0
  # 被停时把子进程也带走 —— 留下一个孤儿占着端口，比不停更糟
  trap_push "proc_stop '$_sp_w_name'" || true
  trap_install || true
  while :; do
    if ! proc_is_running "$_sp_w_name"; then
      if [ "$_sp_w_consec" -gt 0 ]; then
        # 退避要看得见：没有退避的重启是风暴，运维要能看出「在等」
        log_info "waiting before the next restart: $_sp_w_backoff s"
        sleep "$_sp_w_backoff"
      fi
      if proc_start "$_sp_w_name" "$@"; then
        _sp_w_up=0
      else
        # 失败计数只加一次（下面那个「没在跑」的分支统一加）——
        # 两处都加会把一次失败算成两次，--max-restarts 的上限就少了一半
        log_error "the watchdog could not start the process: $_sp_w_name"
      fi
    fi
    sleep "$_sp_w_interval"
    if proc_is_running "$_sp_w_name"; then
      _sp_w_up=$((_sp_w_up + 1))
      if [ "$_sp_w_up" -ge 3 ]; then
        # 连续活过三个周期 ⇒ 之前那次挂掉是偶发，退避归零
        _sp_w_backoff=1
        _sp_w_consec=0
      fi
    else
      _sp_w_backoff=$((_sp_w_backoff * 2))
      if [ "$_sp_w_backoff" -gt "$_sp_w_backoff_max" ]; then
        _sp_w_backoff=$_sp_w_backoff_max
      fi
      _sp_w_consec=$((_sp_w_consec + 1))
    fi
    if [ "$_sp_w_restarts" -gt 0 ] && [ "$_sp_w_consec" -ge "$_sp_w_restarts" ]; then
      log_error "the watchdog gave up after too many failed restarts: $_sp_w_name"
      _sp_w_rc=1
      break
    fi
  done
  proc_stop "$_sp_w_name" || true
  return "$_sp_w_rc"
}

# ---- 平台探测与前置检查（与主库同名同义）----

# SK_OS / SK_ARCH —— 与主库同名同义。主库用 \$OSTYPE 零 fork；设备侧没有可靠
# 的 OSTYPE 口径 ⇒ 装载时各 fork 一次 uname（只在 source 这份库时跑一次）。
_sk_posix_os_detect() {
  case "$(uname -s 2>/dev/null)" in
    linux* | Linux*) SK_OS=linux ;;
    darwin* | Darwin*) SK_OS=darwin ;;
    *) SK_OS=other ;;
  esac
  case "$(uname -m 2>/dev/null)" in
    arm64* | aarch64*) SK_ARCH=aarch64 ;;
    x86_64* | amd64*) SK_ARCH=x86_64 ;;
    *) SK_ARCH=other ;;
  esac
}
_sk_posix_os_detect

# os_name —— linux | darwin | other
os_name() { printf '%s\n' "$SK_OS"; }

# os_arch —— x86_64 | aarch64 | other
os_arch() { printf '%s\n' "$SK_ARCH"; }

# os_is_root —— 当前是否以 root 身份运行（id -u 为 0 ⇒ 0，否则 1）
os_is_root() {
  if [ "$(id -u 2>/dev/null)" = "0" ]; then
    return 0
  fi
  return 1
}

# os_has_cmd CMD... —— 零参数退 2；任一命令缺失退 1（与主库同口径，不记 SK_ERRMSG）
os_has_cmd() {
  if [ "$#" -lt 1 ]; then
    log_error "Usage: os_has_cmd CMD..."
    return 2
  fi
  for _sp_c in "$@"; do
    if ! command -v "$_sp_c" >/dev/null 2>&1; then
      return 1
    fi
  done
  return 0
}

# require_cmd CMD... —— 零参数退 2；缺命令退 3 并记 SK_ERRMSG（与主库同口径）
require_cmd() {
  if [ "$#" -lt 1 ]; then
    log_error "Usage: require_cmd CMD..."
    return 2
  fi
  for _sp_c in "$@"; do
    if ! command -v "$_sp_c" >/dev/null 2>&1; then
      log_error "Required command not found: $_sp_c"
      return 3
    fi
  done
  return 0
}

# ---- 能力查询 ----

# posix_capable NAME —— 这个函数在 POSIX 子集里能用吗
#
# 设备侧脚本据此判断「这条能不能用」，而不是靠试 —— 试出来的失败往往是
# 「装上就挂」，而现场装不了 shellkit 补救。
posix_capable() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    return 2
  fi
  if command -v "$1" >/dev/null 2>&1; then
    return 0
  fi
  return 1
}
