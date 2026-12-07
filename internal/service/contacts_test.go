package service

import (
	"context"
	"testing"

	"lanxin-board/internal/lanxinsource"
)

type contactTestLanxin struct{}

func (contactTestLanxin) SendText(context.Context, string, string, bool) (string, error) {
	return "", nil
}
func (contactTestLanxin) Revoke(context.Context, string, bool) error { return nil }
func (contactTestLanxin) AuthStatus() lanxinsource.AuthStatus {
	return lanxinsource.AuthStatus{StaffID: "self"}
}
func (contactTestLanxin) SearchStaff(context.Context, string) ([]lanxinsource.Contact, error) {
	return []lanxinsource.Contact{
		{StaffID: "self", Name: "我"},
		{StaffID: "u1", Name: "同事A", Sectors: []string{"研发中心"}},
	}, nil
}

func TestSearchContactsFiltersSelf(t *testing.T) {
	svc := New(Deps{Lanxin: contactTestLanxin{}})
	contacts, err := svc.SearchContacts(context.Background(), "同事")
	if err != nil {
		t.Fatal(err)
	}
	if len(contacts) != 1 || contacts[0].StaffID != "u1" || contacts[0].Name != "同事A" {
		t.Fatalf("contacts=%+v", contacts)
	}
	if _, err := svc.SearchContacts(context.Background(), " "); err == nil {
		t.Fatal("empty keyword must fail")
	}
}
