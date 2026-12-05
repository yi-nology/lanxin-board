// Package audit 把「看板代发的每一条消息」写进 append-only 哈希链，
// 事后可 verify 查证不可篡改。哈希内核用 pkg/auditchain，IO 用 JSONL。
//
// 写入方（Append）与校验方（Verify）共享同一个 *auditchain.Chain 实例，
// 因此 canonical 字段序只有一处定义（见 canonical）。首行 PrevHash 取
// auditchain.GenesisHash；重启后从链尾恢复 lastHash/lastID 继续接链。
package audit

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	auditchain "github.com/oekit/pkg/auditchain"
)

// Event 一行审计记录。字段序即 canonical 序（写入与校验共享同一顺序）。
// Ts 为 RFC3339Nano 字符串；Append 负责解析、归一（UTC + 微秒）后落盘。
type Event struct {
	ID       uint64 `json:"id"`
	Ts       string `json:"ts"`
	Actor    string `json:"actor"`
	Action   string `json:"action"`
	ChatID   string `json:"chat_id"`
	ChatName string `json:"chat_name"`
	TextHash string `json:"text_hash"`
	Origin   string `json:"origin"`
	Result   string `json:"result"`
	MsgID    string `json:"msg_id,omitempty"`
	ErrCode  int    `json:"err_code,omitempty"`
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
}

// Log 一个审计日志文件（append-only JSONL）。并发安全；Close 后不可再写。
type Log struct {
	mu       sync.Mutex
	path     string
	chain    *auditchain.Chain[Event]
	file     *os.File
	lastHash string
	lastID   uint64
}

// canonical 行 → canonical 字段序。Append 与 Verify 共用同一 *Chain 实例，
// 因此字段序不可能分叉；改动此处即全链历史失效，属破坏性变更。
func canonical(ev Event) []string {
	return []string{strconv.FormatUint(ev.ID, 10), ev.Ts, ev.Actor, ev.Action,
		ev.ChatID, ev.TextHash, ev.Origin, ev.Result, ev.MsgID,
		strconv.Itoa(ev.ErrCode), ev.PrevHash}
}

// New 打开/创建审计日志，并从链尾恢复 lastHash/lastID。
// 缺失文件、空文件或末行缺失都从创世锚起链；任一现存行不是合法 JSON 或
// 缺少链字段（hash/prev_hash）时返回错误并指明行号（不静默跳过：损坏行
// 意味着链已不可信）。
func New(path string) (*Log, error) {
	chain, err := auditchain.NewChain[Event](canonical)
	if err != nil {
		return nil, err
	}
	l := &Log{path: path, chain: chain, lastHash: auditchain.GenesisHash}
	if err := l.resume(); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l.file = file
	return l, nil
}

// resume 扫描既有文件，把 lastHash/lastID 定位到链尾。
func (l *Log) resume() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	// 非空文件末行必须以 \n 结尾：O_APPEND 写会把下一条事件直接拼到残缺行
	// 尾部（两行合一），整条链从该行起不可读。这里显式拒绝并给出修复路径，
	// 不做静默拼接。
	if err := requireTrailingNewline(f, l.path); err != nil {
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	line := 0
	for sc.Scan() {
		line++
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return fmt.Errorf("审计日志 %s 第 %d 行损坏: %w", l.path, line, err)
		}
		if err := validateRow(ev); err != nil {
			return fmt.Errorf("审计日志 %s 第 %d 行损坏: %w", l.path, line, err)
		}
		l.lastHash, l.lastID = ev.Hash, ev.ID
	}
	return sc.Err()
}

// requireTrailingNewline 检查非空文件最后一字节是否为 '\n'，检查后把读取
// 位置复位到文件头。空文件视为合法（尚无任何行）。
func requireTrailingNewline(f *os.File, path string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() == 0 {
		return nil
	}
	if _, err := f.Seek(-1, io.SeekEnd); err != nil {
		return err
	}
	var last [1]byte
	if _, err := io.ReadFull(f, last[:]); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if last[0] != '\n' {
		return fmt.Errorf("审计日志 %s 末行缺少换行符（可能上次写入被截断）；请补换行或删除残缺行后重启", path)
	}
	return nil
}

// validateRow 校验已解析行的链字段形状。合法 JSON 但不是审计行的内容
// （如 "{}"）若被当作链尾，会让后续 Append 以空 PrevHash 接链、整条链
// 从此不可校验——必须在此拦下。
func validateRow(ev Event) error {
	if len(ev.Hash) != sha256.Size*2 {
		return fmt.Errorf("hash 长度非法: %q", ev.Hash)
	}
	if _, err := hex.DecodeString(ev.Hash); err != nil {
		return fmt.Errorf("hash 非 hex: %w", err)
	}
	if len(ev.PrevHash) != sha256.Size*2 {
		return fmt.Errorf("prev_hash 长度非法: %q", ev.PrevHash)
	}
	if _, err := hex.DecodeString(ev.PrevHash); err != nil {
		return fmt.Errorf("prev_hash 非 hex: %w", err)
	}
	return nil
}

// normalizeTs 校验并归一事件时间：空串取当前时间；RFC3339Nano / RFC3339
// 可解析；其余报错（不做静默 now 兜底）。返回 UTC + 微秒截断后的
// RFC3339Nano 串，写入与校验读回的是同一个字符串。
func normalizeTs(s string) (string, error) {
	if s == "" {
		return auditchain.NormalizeTs(time.Now()).Format(time.RFC3339Nano), nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		if t, err = time.Parse(time.RFC3339, s); err != nil {
			return "", fmt.Errorf("审计事件时间 %q 无法解析（需 RFC3339）: %w", s, err)
		}
	}
	return auditchain.NormalizeTs(t).Format(time.RFC3339Nano), nil
}

// Append 追加一行并 fsync。ID 与 PrevHash 由链尾决定，调用方传入值被覆盖。
func (l *Log) Append(ev Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return errors.New("audit: 审计日志已关闭")
	}
	ts, err := normalizeTs(ev.Ts)
	if err != nil {
		return err
	}
	ev.ID = l.lastID + 1
	ev.Ts = ts
	ev.PrevHash = l.lastHash
	ev.Hash = l.chain.HashRow(ev)
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := l.file.Write(append(b, '\n')); err != nil {
		return err
	}
	// 行已落盘（对读者可见），链尾必须先推进：若 Sync 失败而状态停留在旧行，
	// 下一次 Append 会以旧 PrevHash 重接，文件里的链立刻分叉。
	l.lastHash, l.lastID = ev.Hash, ev.ID
	return l.file.Sync()
}

// Verify 逐行重算哈希并核对前后链接，首行须衔接创世锚。
// (res, nil) 为走查完成——链断是数据事实，看 res.OK/FirstBrokenID/Reason；
// (_, err) 仅表示文件读不动或行不可解析，此时链完整性未知。
func (l *Log) Verify() (auditchain.VerifyResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path)
	if err != nil {
		return auditchain.VerifyResult{}, err
	}
	defer f.Close()
	var records []auditchain.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	line := 0
	for sc.Scan() {
		line++
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return auditchain.VerifyResult{}, fmt.Errorf("解析审计 %s 第 %d 行: %w", l.path, line, err)
		}
		records = append(records, auditchain.Record{
			ID:        strconv.FormatUint(ev.ID, 10),
			Canonical: l.chain.Canonicalize(ev),
			PrevHash:  ev.PrevHash,
			Hash:      ev.Hash,
		})
	}
	if err := sc.Err(); err != nil {
		return auditchain.VerifyResult{}, err
	}
	return auditchain.Verify(auditchain.SliceSource(records))
}

// Close 关闭底层文件；可重复调用。
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// HashText 消息正文的短哈希（sha256 前 16 个 hex 字符）：审计只留指纹，
// 不落原文。
func HashText(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])[:16]
}
