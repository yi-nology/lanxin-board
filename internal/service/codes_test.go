package service

import (
	"context"
	"testing"
	"time"

	"lanxin-board/internal/otp"
)

func TestCodesInjectedProviderFiltersExpired(t *testing.T) {
	now := time.Now()
	svc := New(Deps{CodesFunc: func(context.Context) ([]otp.Code, error) {
		return []otp.Code{
			{Code: "111111", ExpiresAt: now.Add(-time.Minute), ReceivedAt: now.Add(-6 * time.Minute)},
			{Code: "222222", ExpiresAt: now.Add(4 * time.Minute), ReceivedAt: now.Add(-time.Minute)},
		}, nil
	}})
	codes, err := svc.Codes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 1 || codes[0].Code != "222222" {
		t.Fatalf("codes=%+v", codes)
	}
}
