//go:build !unix

package daemon

import "os"

// checkPrivate trusts the folder's ACL: on Windows the user cache directory
// (%LocalAppData%) is private to its user already.
func checkPrivate(string, os.FileInfo) error { return nil }
