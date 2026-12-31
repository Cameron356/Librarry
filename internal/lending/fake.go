package lending

import (
	"context"
	"sync"
)

// Fake is a scriptable Provider for tests. Nil hooks fall back to sensible
// defaults (empty search, ErrUnsupported for holds/renew/place-hold).
type Fake struct {
	KindName     string
	Capsv        Capabilities
	TestRes      TestResult
	OnSearch     func(Query) ([]Holding, error)
	OnBorrow     func(BorrowRequest) (*Loan, error)
	OnDownload   func(*Loan, DownloadOptions) (*Artifact, error)
	OnReturn     func(*Loan) error
	OnRenew      func(*Loan, int) (*Loan, error)
	OnSync       func() (*AccountState, error)
	OnHolds      func() ([]Hold, error)
	OnPlaceHold  func(titleID, format string) (*Hold, error)
	OnCancelHold func(*Hold) error
	OnQuota      func() (*QuotaInfo, error)

	mtx   sync.Mutex
	Calls []string
}

func (f *Fake) record(call string) {
	f.mtx.Lock()
	f.Calls = append(f.Calls, call)
	f.mtx.Unlock()
}

// CallCount returns how many times a method was called.
func (f *Fake) CallCount(name string) int {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	n := 0
	for _, c := range f.Calls {
		if c == name {
			n++
		}
	}
	return n
}

func (f *Fake) Kind() string { return f.KindName }
func (f *Fake) Capabilities() Capabilities {
	if f.Capsv == (Capabilities{}) {
		return Capabilities{Search: true, Borrow: true, Download: true, Return: true}
	}
	return f.Capsv
}
func (f *Fake) Test(ctx context.Context, c *Cred) TestResult {
	f.record("Test")
	if f.TestRes.Status != "" {
		return f.TestRes
	}
	return TestResult{OK: true, Status: "ok", Message: "ok"}
}
func (f *Fake) Search(ctx context.Context, q Query) ([]Holding, error) {
	f.record("Search")
	if f.OnSearch != nil {
		return f.OnSearch(q)
	}
	return nil, nil
}
func (f *Fake) Borrow(ctx context.Context, r BorrowRequest) (*Loan, error) {
	f.record("Borrow")
	if f.OnBorrow != nil {
		return f.OnBorrow(r)
	}
	return nil, ErrUnsupported
}
func (f *Fake) Download(ctx context.Context, l *Loan, opts DownloadOptions) (*Artifact, error) {
	f.record("Download")
	if f.OnDownload != nil {
		return f.OnDownload(l, opts)
	}
	return nil, ErrUnsupported
}
func (f *Fake) Return(ctx context.Context, l *Loan) error {
	f.record("Return")
	if f.OnReturn != nil {
		return f.OnReturn(l)
	}
	return ErrUnsupported
}
func (f *Fake) Renew(ctx context.Context, l *Loan, days int) (*Loan, error) {
	f.record("Renew")
	if f.OnRenew != nil {
		return f.OnRenew(l, days)
	}
	return nil, ErrUnsupported
}
func (f *Fake) Sync(ctx context.Context) (*AccountState, error) {
	f.record("Sync")
	if f.OnSync != nil {
		return f.OnSync()
	}
	return &AccountState{}, nil
}
func (f *Fake) Holds(ctx context.Context) ([]Hold, error) {
	f.record("Holds")
	if f.OnHolds != nil {
		return f.OnHolds()
	}
	return nil, ErrUnsupported
}
func (f *Fake) PlaceHold(ctx context.Context, titleID, format string) (*Hold, error) {
	f.record("PlaceHold")
	if f.OnPlaceHold != nil {
		return f.OnPlaceHold(titleID, format)
	}
	return nil, ErrUnsupported
}
func (f *Fake) CancelHold(ctx context.Context, h *Hold) error {
	f.record("CancelHold")
	if f.OnCancelHold != nil {
		return f.OnCancelHold(h)
	}
	return ErrUnsupported
}
func (f *Fake) Quota(ctx context.Context) (*QuotaInfo, error) {
	f.record("Quota")
	if f.OnQuota != nil {
		return f.OnQuota()
	}
	return &QuotaInfo{}, nil
}

// FakeBrowser is a scriptable Browser for tests.
type FakeBrowser struct {
	Session *Session
	Err     error
	ACSM    []byte
	ACSMErr error
	Calls   []string
}

func (b *FakeBrowser) AcquireLibby(ctx context.Context, key string, cred *Cred, profileDir string) (*Session, error) {
	b.Calls = append(b.Calls, "AcquireLibby")
	if b.Err != nil {
		return nil, b.Err
	}
	return b.Session, nil
}

func (b *FakeBrowser) DownloadLibbyACSM(ctx context.Context, sess *Session, titleID string) ([]byte, error) {
	b.Calls = append(b.Calls, "DownloadLibbyACSM")
	if b.ACSMErr != nil {
		return nil, b.ACSMErr
	}
	return b.ACSM, nil
}

// FakeLCP records unlock arguments (never logs the passphrase).
type FakeLCP struct {
	Out     string
	Err     error
	Epub    string
	License []byte
	OutPath string
	Hint    string
	Data    []byte
	PassLen int
}

func (f *FakeLCP) Unlock(ctx context.Context, epubPath string, license []byte, passphrase string, outPath string) error {
	f.Epub = epubPath
	f.License = license
	f.OutPath = outPath
	f.PassLen = len(passphrase)
	f.Hint = passphrase
	if f.Err != nil {
		return f.Err
	}
	if err := writeFakeEpub(outPath, f.Data); err != nil {
		return err
	}
	return nil
}
