// Package hoopla is the Hoopla capability stub. Hoopla consumer consumption is
// streaming/Widevine-only and no downloadable patron file API exists, so a
// hoopla_card credential is stored but unsupported: Test reports
// "unsupported" and every loan operation returns lending.ErrUnsupported.
package hoopla

import (
	"context"

	"github.com/Cameron356/librarry/internal/lending"
)

const kind = "hoopla_card"

func init() {
	lending.Register(kind, func(env *lending.Env, cred *lending.Cred) lending.Provider {
		return New(env, cred)
	})
}

// Provider implements the unsupported Hoopla stub.
type Provider struct {
	env  *lending.Env
	cred *lending.Cred
}

// New builds the stub.
func New(env *lending.Env, cred *lending.Cred) *Provider { return &Provider{env: env, cred: cred} }

func (p *Provider) Kind() string { return kind }

func (p *Provider) Capabilities() lending.Capabilities {
	return lending.Capabilities{Search: true}
}

func (p *Provider) Test(ctx context.Context, c *lending.Cred) lending.TestResult {
	return lending.TestResult{
		OK: false, Status: "unsupported",
		Message: "Hoopla is streaming-only; there is no downloadable file — nothing to test",
	}
}

func (p *Provider) Search(ctx context.Context, q lending.Query) ([]lending.Holding, error) {
	// Optional unauthenticated catalog lookup is out of scope; report empty.
	return nil, nil
}

func (p *Provider) Borrow(ctx context.Context, r lending.BorrowRequest) (*lending.Loan, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) Download(ctx context.Context, l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) Return(ctx context.Context, l *lending.Loan) error {
	return lending.ErrUnsupported
}

func (p *Provider) Renew(ctx context.Context, l *lending.Loan, days int) (*lending.Loan, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) Sync(ctx context.Context) (*lending.AccountState, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) Holds(ctx context.Context) ([]lending.Hold, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) PlaceHold(ctx context.Context, titleID, format string) (*lending.Hold, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) CancelHold(ctx context.Context, h *lending.Hold) error {
	return lending.ErrUnsupported
}

func (p *Provider) Quota(ctx context.Context) (*lending.QuotaInfo, error) {
	return nil, lending.ErrUnsupported
}
