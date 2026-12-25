//go:build !unix

package journal

import "io/fs"

func ownedByMe(fs.FileInfo) bool { return true }
