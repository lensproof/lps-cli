//go:build windows

package cli

import "io/fs"

// umask has no meaning here; the permission bits are mostly ignored.
func umask() fs.FileMode { return 0 }
