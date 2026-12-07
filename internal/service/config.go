package service

import (
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
)

// ConfigView 重新从磁盘读取配置，返回网页可读写的完整视图。重新读取而不是
// 用启动快照，用户手改 config.yaml 后刷新设置页也能看到最新值。
func (s *Service) ConfigView() (appconf.View, error) {
	if s.configPath == "" {
		return appconf.View{}, bizerr.NewBadRequestError("配置路径未初始化")
	}
	cfg, err := appconf.Load(s.configPath)
	if err != nil {
		return appconf.View{}, bizerr.NewBadRequestError("配置读取失败: " + err.Error())
	}
	return appconf.ViewFromConfig(cfg, s.configPath), nil
}

// SaveConfig 校验并原子写入 config.yaml。配置在启动时装配（监听、数据库、
// 同步器、LLM 客户端等），因此保存后必须重启 daemon 才能全部生效。
func (s *Service) SaveConfig(v appconf.View) error {
	if s.configPath == "" {
		return bizerr.NewBadRequestError("配置路径未初始化")
	}
	cfg := appconf.ConfigFromView(v)
	if err := appconf.Validate(cfg); err != nil {
		return bizerr.NewBadRequestError(err.Error())
	}
	if err := appconf.Save(s.configPath, cfg); err != nil {
		return err
	}
	return nil
}
