package rules

import (
	"embed"
	"sort"
)

//go:embed presets/*.yaml
var presetFS embed.FS

// Preset 是设置页可一键载入的规则片段；保存后仍走严格校验与热替换。
type Preset struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

var presetMeta = map[string]struct {
	title string
	desc  string
}{
	"ops":      {"运维", "只看生产告警，静音观测群/巡检噪音"},
	"personal": {"个人降噪", "过滤机器人播报与推广，保留真人待回复"},
	"release":  {"发布", "关注上线/回滚关键词，按 release 单号归并"},
}

// Presets 返回内嵌的规则预设（按 ID 排序，内容为完整 YAML 片段）。
func Presets() []Preset {
	entries, err := presetFS.ReadDir("presets")
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	out := make([]Preset, 0, len(ids))
	for _, name := range ids {
		id := name[:len(name)-len(".yaml")]
		b, err := presetFS.ReadFile("presets/" + name)
		if err != nil {
			continue
		}
		meta, ok := presetMeta[id]
		if !ok {
			meta.title, meta.desc = id, "自定义规则预设"
		}
		out = append(out, Preset{ID: id, Title: meta.title, Description: meta.desc, Content: string(b)})
	}
	return out
}
