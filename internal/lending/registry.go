package lending

import (
	"sort"
	"sync"
)

// Factory builds a Provider bound to a credential.
type Factory func(env *Env, cred *Cred) Provider

var (
	factoryMu sync.RWMutex
	factories = map[string]Factory{}
)

// Register installs the provider factory for a credential kind. Providers call
// this from init(); tests may override and restore via FactoryFor.
func Register(kind string, f Factory) {
	factoryMu.Lock()
	factories[kind] = f
	factoryMu.Unlock()
}

// FactoryFor returns the registered factory for kind (nil if none).
func FactoryFor(kind string) Factory {
	factoryMu.RLock()
	defer factoryMu.RUnlock()
	return factories[kind]
}

// Build constructs the provider for a credential. ErrUnsupported when the kind
// has no implementation (e.g. hoopla_card is stored but unsupported).
func Build(env *Env, cred *Cred) (Provider, error) {
	if f := FactoryFor(cred.Kind); f != nil {
		return f(env, cred), nil
	}
	return nil, ErrUnsupported
}

// KindMeta is the registry metadata for GET /sources.
type KindMeta struct {
	Kind              string
	Label             string
	Description       string
	Implemented       bool
	UnsupportedReason string
	Capabilities      []string
}

var kindMetas = []KindMeta{
	{Kind: "libby_card", Label: "Libby / OverDrive library card", Description: "Read public-library ebooks",
		Implemented: true, Capabilities: []string{"search", "borrow", "download", "return", "renew", "holds"}},
	{Kind: "hoopla_card", Label: "Hoopla library card", Description: "Borrow Hoopla ebooks",
		Implemented: false, UnsupportedReason: "streaming-only; no downloadable file", Capabilities: []string{"search"}},
	{Kind: "ia_account", Label: "Internet Archive account", Description: "Borrow from archive.org",
		Implemented: true, Capabilities: []string{"search", "borrow", "download", "return"}},
	{Kind: "zlib_account", Label: "Z-Library account", Description: "Z-Library downloads",
		Implemented: true, Capabilities: []string{"search", "download"}},
	{Kind: "zlib_phone", Label: "Z-Library via Android phone", Description: "Phone-driven Z-Library downloads",
		Implemented: true, Capabilities: []string{"search", "download"}},
	{Kind: "libgen", Label: "Libgen", Description: "Built-in Library Genesis source",
		Implemented: true, Capabilities: []string{"search", "download"}},
	{Kind: "hardcover_token", Label: "Hardcover API token", Description: "Metadata enrichment via Hardcover",
		Implemented: true, Capabilities: []string{"metadata"}},
	{Kind: "kavita_api", Label: "Kavita API key", Description: "Kavita library integration",
		Implemented: true, Capabilities: []string{"verify"}},
	{Kind: "owned", Label: "Owned / manual", Description: "Files you already own",
		Implemented: true, Capabilities: []string{"import"}},
}

// Metas returns all credential kind metadata in registry order.
func Metas() []KindMeta {
	out := make([]KindMeta, len(kindMetas))
	copy(out, kindMetas)
	return out
}

// Meta returns metadata for one kind.
func Meta(kind string) KindMeta {
	for _, m := range kindMetas {
		if m.Kind == kind {
			return m
		}
	}
	return KindMeta{Kind: kind, Implemented: false, UnsupportedReason: "unknown kind"}
}

// CapabilitiesFor returns the Capabilities struct for a registered provider,
// or zero capabilities when unsupported.
func CapabilitiesFor(kind string) Capabilities {
	switch kind {
	case "libby_card":
		return Capabilities{Search: true, Borrow: true, Download: true, Return: true, Renew: true, Holds: true, Quota: true}
	case "ia_account":
		return Capabilities{Search: true, Borrow: true, Download: true, Return: true, Quota: true}
	case "zlib_account":
		return Capabilities{Search: true, Borrow: true, Download: true, Quota: true}
	case "hoopla_card":
		return Capabilities{Search: true}
	}
	return Capabilities{}
}

// LendingKinds returns the kinds that participate in the priority chain.
func LendingKinds() []string {
	return []string{"libby_card", "ia_account", "zlib_account"}
}

// IsLendingKind reports whether kind is a lending (credential-backed) source.
func IsLendingKind(kind string) bool {
	for _, k := range LendingKinds() {
		if k == kind {
			return true
		}
	}
	return false
}

// SupportedKindsList returns the sorted lending kinds (helper for UI).
func SupportedKindsList() []string {
	out := append([]string{}, LendingKinds()...)
	sort.Strings(out)
	return out
}
