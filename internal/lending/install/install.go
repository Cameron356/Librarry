// Package install blank-imports the lending providers so their init()
// functions register with the lending registry.
package install

import (
	_ "github.com/Cameron356/librarry/internal/lending/hoopla"
	_ "github.com/Cameron356/librarry/internal/lending/ia"
	_ "github.com/Cameron356/librarry/internal/lending/libby"
	_ "github.com/Cameron356/librarry/internal/lending/zlib"
)
