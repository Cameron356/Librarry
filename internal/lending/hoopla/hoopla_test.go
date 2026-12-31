package hoopla

import (
	"context"
	"errors"
	"testing"

	"github.com/Cameron356/librarry/internal/lending"
)

func TestHooplaIsUnsupported(t *testing.T) {
	p := New(&lending.Env{}, &lending.Cred{Kind: "hoopla_card"})
	res := p.Test(context.Background(), &lending.Cred{})
	if res.OK || res.Status != "unsupported" {
		t.Fatalf("test=%+v", res)
	}
	if res.Message == "" {
		t.Fatal("unsupported message empty")
	}
	if caps := p.Capabilities(); !caps.Search || caps.Borrow || caps.Download || caps.Holds || caps.Renew {
		t.Fatalf("caps=%+v", caps)
	}
	if _, err := p.Borrow(context.Background(), lending.BorrowRequest{}); !errors.Is(err, lending.ErrUnsupported) {
		t.Fatalf("borrow err=%v", err)
	}
	if _, err := p.Download(context.Background(), &lending.Loan{}, lending.DownloadOptions{}); !errors.Is(err, lending.ErrUnsupported) {
		t.Fatalf("download err=%v", err)
	}
	if _, err := p.Renew(context.Background(), &lending.Loan{}, 14); !errors.Is(err, lending.ErrUnsupported) {
		t.Fatalf("renew err=%v", err)
	}
	if _, err := p.Holds(context.Background()); !errors.Is(err, lending.ErrUnsupported) {
		t.Fatalf("holds err=%v", err)
	}
}
