package lending

import (
	"context"

	"github.com/Cameron356/librarry/internal/store"
)

// QuotaLimit resolves the daily quota limit for a credential+source:
// per-credential override first, then the loans.quota.<source> setting.
// 0 means no local cap.
func QuotaLimit(env *Env, cred *Cred, source string) int {
	if cred != nil {
		switch source {
		case "libby":
			if n := cred.SettingInt("max_loans", 0); n > 0 {
				return n
			}
		case "zlib":
			if n := cred.SettingInt("daily_limit", 0); n > 0 {
				return n
			}
		}
	}
	if env == nil || env.DB == nil {
		return 0
	}
	switch source {
	case "libby":
		return env.DB.SettingInt(context.Background(), "loans.quota.libby", 10)
	case "ia":
		return env.DB.SettingInt(context.Background(), "loans.quota.ia", 0)
	case "zlib":
		if n := env.DB.SettingInt(context.Background(), "zlib.daily_limit", 0); n > 0 {
			return n
		}
		return env.DB.SettingInt(context.Background(), "loans.quota.zlib", 10)
	}
	return 0
}

// QuotaFor returns the today quota info for a credential+source.
func QuotaFor(env *Env, cred *Cred, source string) *QuotaInfo {
	day := env.Today()
	limit := QuotaLimit(env, cred, source)
	used := 0
	if env != nil && env.DB != nil && cred != nil {
		if u, l := env.DB.QuotaForDay(context.Background(), cred.ID, source, day); l > 0 {
			used = int(u)
			if limit == 0 {
				limit = int(l)
			}
		} else {
			used = int(u)
		}
	}
	return &QuotaInfo{Limit: limit, Used: used, Day: day}
}

// QuotaExhausted reports whether today's usage reached the local cap.
func QuotaExhausted(env *Env, cred *Cred, source string) bool {
	q := QuotaFor(env, cred, source)
	return q != nil && q.Limit > 0 && q.Used >= q.Limit
}

// AddQuota increments today's quota counter (never on a failed borrow).
func AddQuota(env *Env, cred *Cred, source string) error {
	if env == nil || env.DB == nil || cred == nil {
		return nil
	}
	limit := int64(QuotaLimit(env, cred, source))
	_, err := env.DB.AddQuotaUsage(context.Background(), cred.ID, source, env.Today(), 1, limit)
	return err
}

// QuotaFromUsage builds a QuotaInfo from a store.Quota row.
func QuotaFromUsage(q *store.Quota) *QuotaInfo {
	if q == nil {
		return nil
	}
	return &QuotaInfo{Limit: int(q.Limit), Used: int(q.Used), Day: q.Day}
}
