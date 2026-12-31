package store

import (
	"database/sql"
)

func nsAny(ns sql.NullString) any {
	if !ns.Valid {
		return nil
	}
	return ns.String
}

func nsp(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

func nfp(ns sql.NullFloat64) *float64 {
	if !ns.Valid {
		return nil
	}
	v := ns.Float64
	return &v
}

func nip(ni sql.NullInt64) *int64 {
	if !ni.Valid {
		return nil
	}
	v := ni.Int64
	return &v
}

func niAny(ni sql.NullInt64) any {
	if !ni.Valid {
		return nil
	}
	return ni.Int64
}

func npAny(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func fpAny(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func spAny(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
