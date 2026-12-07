package service

import (
	"context"
	"strings"
	"unicode/utf8"

	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/lanxinsource"
)

// StaffSearcher 是通讯录搜索能力；*lanxinsource.Source 已满足。测试或
// 其他消息源不实现时返回明确的“不支持”，不影响看板其他功能。
type StaffSearcher interface {
	SearchStaff(ctx context.Context, keyword string) ([]lanxinsource.Contact, error)
}

const maxContactSearchRune = 50

// SearchContacts 搜索企业通讯录，过滤自己，最多返回 20 个结果。
func (s *Service) SearchContacts(ctx context.Context, keyword string) ([]lanxinsource.Contact, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, bizerr.NewBadRequestError("搜索关键词不能为空")
	}
	if utf8.RuneCountInString(keyword) > maxContactSearchRune {
		return nil, bizerr.NewBadRequestError("搜索关键词过长（最多 50 个字符）")
	}
	searcher, ok := s.lanxin.(StaffSearcher)
	if !ok {
		return nil, bizerr.NewBadRequestError("当前消息源不支持通讯录搜索")
	}
	contacts, err := searcher.SearchStaff(ctx, keyword)
	if err != nil {
		return nil, bizerr.NewBizErrorWithStatus(50201, 502, "通讯录搜索失败: "+err.Error())
	}
	self := s.lanxin.AuthStatus().StaffID
	out := make([]lanxinsource.Contact, 0, len(contacts))
	for _, c := range contacts {
		if c.StaffID == "" || c.Name == "" || (self != "" && c.StaffID == self) {
			continue
		}
		out = append(out, c)
		if len(out) == 20 {
			break
		}
	}
	return out, nil
}
