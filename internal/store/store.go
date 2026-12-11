package store

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/oekit/gormx"
	"github.com/oekit/gormx/datatypes"
	"github.com/oekit/gormx/migrate"
	"github.com/oekit/gormx/sqlitedrv"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed migrations/V1__init.sql
var initSQL string

//go:embed migrations/V2__llm.sql
var llmSQL string

type Store struct {
	db *gorm.DB
}

func Open(dsn string) (*Store, error) {
	return OpenWithOptions(dsn)
}

// OpenWithOptions 与 Open 相同，但把 gormx.OpenOption 透传给 sqlitedrv.Open。
// daemon 用它在 SQL 日志层对消息正文字段（text/snippet/title/content）做
// 列级脱敏（gormx 默认 Info logger 会打印完整绑定值）。
func OpenWithOptions(dsn string, opts ...gormx.OpenOption) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("store: 空 DSN")
	}
	if err := os.MkdirAll(filepath.Dir(dsn), 0o700); err != nil {
		return nil, err
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	full := dsn + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sqlitedrv.Open(full, opts...)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite: %w", err)
	}
	_ = os.Chmod(dsn, 0o600)
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Chmod(dsn+suffix, 0o600)
	}
	return &Store{db: db}, nil
}

// Migrate 依次执行 V1（建表）与 V2（items 增加 LLM 列）。
//
// V1 全部是 CREATE ... IF NOT EXISTS，可重复执行；V2 是 ALTER TABLE ADD
// COLUMN，SQLite 重复加列会报 duplicate column name。这里对 V2 使用
// migrate.IsIgnorableError 跳过「列已存在」，因此 Migrate 对全新库、
// 已有 V1 库（升级）以及重复调用都幂等；升级不会改动既有行，新列由
// DEFAULT 填充。
func (s *Store) Migrate(ctx context.Context) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := execMigration(tx, "V1__init.sql", initSQL, false); err != nil {
			return err
		}
		if err := execMigration(tx, "V2__llm.sql", llmSQL, true); err != nil {
			return err
		}
		return nil
	})
}

// execMigration 按分号切分并逐条执行脚本。skipIgnorable 为 true 时：
//   - ALTER ADD COLUMN 先查列是否已存在，存在则跳过执行——避免每次启动
//     都触发一次 SQLite duplicate column 错误并被 gormx logger 打成 ERROR
//     （功能上幂等，但日志会把使用者吓到，见 open-source 试装反馈）；
//   - 其余「已存在」类错误（重复索引等）仍按 IsIgnorableError 容忍。
//
// 其它错误一律上抛，避免 schema 半升级却静默成功。
func execMigration(tx *gorm.DB, name, script string, skipIgnorable bool) error {
	stmts, err := migrate.SplitStatements(script)
	if err != nil {
		return fmt.Errorf("解析迁移脚本 %s: %w", name, err)
	}
	for _, st := range stmts {
		if strings.TrimSpace(st) == "" {
			continue
		}
		if skipIgnorable {
			if table, col, ok := parseAddColumn(st); ok {
				exists, cerr := columnExists(tx, table, col)
				if cerr == nil && exists {
					continue
				}
				// 查询失败时退回执行 + IsIgnorableError 兜底。
			}
		}
		if err := tx.Exec(st).Error; err != nil {
			if skipIgnorable && migrate.IsIgnorableError(err) {
				continue
			}
			return fmt.Errorf("执行迁移脚本 %s 失败: %w", name, err)
		}
	}
	return nil
}

// addColumnRE 匹配 SQLite 的 ALTER TABLE ... ADD COLUMN（可带双/单引号标识符）。
var addColumnRE = regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+["']?([A-Za-z_][A-Za-z0-9_]*)["']?\s+ADD\s+COLUMN\s+["']?([A-Za-z_][A-Za-z0-9_]*)`)

// parseAddColumn 从 ALTER 语句中提取表名与列名；非 ADD COLUMN 返回 ok=false。
func parseAddColumn(stmt string) (table, col string, ok bool) {
	m := addColumnRE.FindStringSubmatch(stmt)
	if len(m) != 3 {
		return "", "", false
	}
	return m[1], m[2], true
}

// columnExists 用 SQLite 的 pragma_table_info 表值函数查列是否存在。
// 注意该函数第二参数是 schema 而非列名，列过滤放在 WHERE（实测传列名会报
// unknown database）。
func columnExists(tx *gorm.DB, table, col string) (bool, error) {
	var n int64
	if err := tx.Raw("SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?", table, col).Scan(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *Store) Close(context.Context) error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func (s *Store) DB() *gorm.DB { return s.db }

func (s *Store) InsertMessages(ctx context.Context, msgs []Message) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	res := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(msgs, 50)
	return int(res.RowsAffected), res.Error
}

func (s *Store) GetItem(ctx context.Context, id string) (*Item, error) {
	var it Item
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&it).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func (s *Store) UpsertItem(ctx context.Context, it Item) error {
	// JSONSlice 的 nil 写入 SQL NULL，而 msg_keys 列是 NOT NULL DEFAULT '[]'：
	// 零值 Item 直接写入会触发约束失败。nil 归一为空切片，落库为 '[]'，
	// 与 schema 声明的默认值语义一致。
	if it.MsgKeys == nil {
		it.MsgKeys = datatypes.JSONSlice[string]{}
	}
	// 同 msg_keys：llm_suggestions 列是 NOT NULL DEFAULT '[]'，nil 会写成
	// SQL NULL 触发约束失败。nil 归一为空切片，语义与「暂无建议」一致。
	if it.LLMSuggestions == nil {
		it.LLMSuggestions = datatypes.JSONSlice[string]{}
	}
	return s.db.WithContext(ctx).Save(&it).Error
}

// CountItems 统计条目数（kind/state 为空表示不过滤）。计数在 SQL 内用
// COUNT(*) 完成，不受列表分页上限（500/1000）影响——列表是给页面看的切片，
// 计数不能随之冻结。
// CountItemsByKind 一次 GROUP BY 统计各 kind 的条目数（state 为空表示
// 不过滤）。返回的 map 覆盖本仓全部 kind（alert/mention/follow/app/pending），
// 未出现的 kind 计数为 0——调用方免写零值兜底。
func (s *Store) CountItemsByKind(ctx context.Context, state string) (map[string]int64, error) {
	type kindCount struct {
		Kind string
		N    int64
	}
	var rows []kindCount
	q := s.db.WithContext(ctx).Model(&Item{}).Select("kind, COUNT(*) AS n")
	if state != "" {
		q = q.Where("state = ?", state)
	}
	if err := q.Group("kind").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]int64{"alert": 0, "mention": 0, "follow": 0, "app": 0, "pending": 0}
	for _, r := range rows {
		out[r.Kind] = r.N
	}
	return out, nil
}

func (s *Store) CountItems(ctx context.Context, kind, state string) (int64, error) {
	q := s.db.WithContext(ctx).Model(&Item{})
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	if state != "" {
		q = q.Where("state = ?", state)
	}
	var n int64
	err := q.Count(&n).Error
	return n, err
}

func (s *Store) ListItems(ctx context.Context, kind, state string, limit int) ([]Item, error) {
	return s.ListItemsPage(ctx, kind, state, limit, 0)
}

// ListItemsPage 按 last_seen 倒序分页读取条目。offset 用于页面“加载更多”，
// 避免积压超过单页上限时静默丢条目。
func (s *Store) ListItemsPage(ctx context.Context, kind, state string, limit, offset int) ([]Item, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	q := s.db.WithContext(ctx).Order("last_seen DESC").Limit(limit).Offset(offset)
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	if state != "" {
		q = q.Where("state = ?", state)
	}
	var items []Item
	return items, q.Find(&items).Error
}

// CountItemChats 统计指定状态下、指定类型的去重会话数，供首页概览
// 在只加载一页明细时仍能显示真实会话规模。
func (s *Store) CountItemChats(ctx context.Context, state string, kinds []string) (int64, error) {
	if len(kinds) == 0 {
		return 0, nil
	}
	var n int64
	q := s.db.WithContext(ctx).Model(&Item{}).Where("state = ?", state).Where("kind IN ?", kinds)
	err := q.Distinct("chat_id").Count(&n).Error
	return n, err
}

func (s *Store) OpenItemsForChat(ctx context.Context, chatID string) ([]Item, error) {
	var items []Item
	err := s.db.WithContext(ctx).Where("chat_id = ? AND state = ?", chatID, StateNew).Order("last_seen DESC").Find(&items).Error
	return items, err
}

// OpenItemsForChatKinds 返回某会话下指定 kind 的全部 new 条目（无 limit）。
// 过滤在 SQL 内完成，避免先截断再按 chat 过滤导致旧条目饿死。
func (s *Store) OpenItemsForChatKinds(ctx context.Context, chatID string, kinds []string) ([]Item, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	var items []Item
	err := s.db.WithContext(ctx).
		Where("chat_id = ? AND state = ? AND kind IN ?", chatID, StateNew, kinds).
		Order("last_seen DESC").Find(&items).Error
	return items, err
}

// ListPendingBefore 返回 last_seen 早于 before 的 new 待回复条目（最旧优先）。
// 时效条件在 SQL 内完成；limit 只限制单批，调用方可分批排空。
func (s *Store) ListPendingBefore(ctx context.Context, before time.Time, limit int) ([]Item, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	var items []Item
	err := s.db.WithContext(ctx).
		Where("kind = ? AND state = ? AND last_seen < ?", "pending", StateNew, before).
		Order("last_seen ASC").Limit(limit).Find(&items).Error
	return items, err
}

func (s *Store) SetItemState(ctx context.Context, id, state, reason string, now time.Time) (bool, error) {
	res := s.db.WithContext(ctx).Model(&Item{}).
		Where("id = ? AND state <> ?", id, state).
		Updates(map[string]any{"state": state, "state_reason": reason, "updated_at": now})
	return res.RowsAffected > 0, res.Error
}

func (s *Store) MetaGet(ctx context.Context, k string) (string, error) {
	var m Meta
	err := s.db.WithContext(ctx).Where("k = ?", k).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	return m.V, err
}

func (s *Store) MetaSet(ctx context.Context, k, v string) error {
	return s.db.WithContext(ctx).Save(&Meta{K: k, V: v}).Error
}

// SaveDigest 写入/覆盖一份日报。digests.id 是日报缓存键（条目集合 + 模型 +
// prompt 版本的 sha256），同一键重新生成时按主键覆盖。
func (s *Store) SaveDigest(ctx context.Context, d Digest) error {
	return s.db.WithContext(ctx).Save(&d).Error
}

// GetDigest 按 id 读取日报；不存在返回 nil, nil（与 GetItem 同口径）。
func (s *Store) GetDigest(ctx context.Context, id string) (*Digest, error) {
	var d Digest
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// LatestDigest 返回 created_at 最新的一份日报；从未生成过时返回 nil, nil
// （与 GetDigest 同口径）。同一时间戳按 id 倒序兜底，保证结果确定。
func (s *Store) LatestDigest(ctx context.Context) (*Digest, error) {
	var d Digest
	err := s.db.WithContext(ctx).Order("created_at DESC, id DESC").First(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) PruneMessages(ctx context.Context, before time.Time) (int64, error) {
	res := s.db.WithContext(ctx).Where("send_time < ?", before).Delete(&Message{})
	return res.RowsAffected, res.Error
}

func (s *Store) PruneItems(ctx context.Context, before time.Time) (int64, error) {
	res := s.db.WithContext(ctx).
		Where("state IN ? AND last_seen < ?", []string{StateDone, StateDismissed, StateExpired, StateResolved}, before).
		Delete(&Item{})
	return res.RowsAffected, res.Error
}

func (s *Store) Activity(ctx context.Context, since time.Time, limit int) ([]Message, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	var msgs []Message
	err := s.db.WithContext(ctx).Where("send_time >= ?", since).Order("send_time DESC").Limit(limit).Find(&msgs).Error
	return msgs, err
}

// RecentChats 按会话聚合最近消息：条数、最后消息时间，按最后活跃倒序。
// 以 chat_id 分组；同一会话改名时展示 SQLite 任取的一行名称（列表用途足够，
// 精确名称可从消息本身获取）。空 chat_id 的异常行不进入列表。
func (s *Store) RecentChats(ctx context.Context, since time.Time, limit int) ([]ChatSummary, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// MAX(send_time) 在 SQLite 里以字符串返回，不能直接 Scan 进 time.Time；
	// 先取字符串再解析，避免聚合列绕过驱动的 time 解析。
	var rows []struct {
		ChatID       string
		ChatName     string
		IsGroup      bool
		MessageCount int64
		LastMessage  string
		LastText     string
	}
	err := s.db.WithContext(ctx).
		Model(&Message{}).
		Select(`chat_id, chat_name, is_group, COUNT(*) AS message_count, MAX(send_time) AS last_message,
			(SELECT substr(m2.text, 1, 200) FROM messages AS m2
			 WHERE m2.chat_id = messages.chat_id AND m2.send_time >= ?
			 ORDER BY m2.send_time DESC LIMIT 1) AS last_text`, since).
		Where("send_time >= ? AND chat_id <> ''", since).
		Group("chat_id").
		Order("last_message DESC").
		Limit(limit).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]ChatSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, ChatSummary{
			ChatID:       r.ChatID,
			ChatName:     r.ChatName,
			IsGroup:      r.IsGroup,
			MessageCount: r.MessageCount,
			LastMessage:  parseDBTime(r.LastMessage),
			LastText:     r.LastText,
		})
	}
	return out, nil
}

// parseDBTime 兼容 sqlite 驱动/聚合返回的几种时间文本形态；解析失败返回
// 零值（列表仍可用，排序已由 SQL 完成）。
func parseDBTime(v string) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ChatMessages 返回某会话 since 之后的消息（按发送时间倒序，最多 500 条）。
// 空 chatID 返回 nil,nil；具体参数校验由 service 负责。
func (s *Store) ChatMessages(ctx context.Context, chatID string, since time.Time, limit int) ([]Message, error) {
	id := strings.TrimSpace(chatID)
	if id == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	var msgs []Message
	err := s.db.WithContext(ctx).
		Where("chat_id = ? AND send_time >= ?", id, since).
		Order("send_time DESC").
		Limit(limit).
		Find(&msgs).Error
	return msgs, err
}

// ChatMessagesBefore 返回某会话在 before（含）之前的最近消息（倒序）。
// 用于条目上下文：拿到条目最后出现时间之前的对话，避免把更晚的消息混进来。
func (s *Store) ChatMessagesBefore(ctx context.Context, chatID string, before time.Time, limit int) ([]Message, error) {
	id := strings.TrimSpace(chatID)
	if id == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var msgs []Message
	err := s.db.WithContext(ctx).
		Where("chat_id = ? AND send_time <= ?", id, before).
		Order("send_time DESC").
		Limit(limit).
		Find(&msgs).Error
	return msgs, err
}

// SearchMessages 在 since 之后的消息里按正文子串搜索（按发送时间倒序）。
// 匹配用 instr(lower(text), lower(?)) 而不是 LIKE：% 与 _ 按字面匹配，
// 无需转义；中文按原样精确匹配，ASCII 大小写不敏感（SQLite lower 只折叠
// ASCII）。query 为空返回 nil,nil，参数校验由 service 负责。
// limit 夹在 1..200：搜索是页面/工具场景，不允许一次拉全库。
func (s *Store) SearchMessages(ctx context.Context, query string, since time.Time, limit int) ([]Message, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	var msgs []Message
	err := s.db.WithContext(ctx).
		Where("send_time >= ? AND instr(lower(text), lower(?)) > 0", since, q).
		Order("send_time DESC").
		Limit(limit).
		Find(&msgs).Error
	return msgs, err
}
