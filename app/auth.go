package app

import (
	"strings"
)

// Signing in, up and out, /me, the password reset and admins' links are the
// framework's accounts and admin packages'. What is left here is for the
// sign-in providers (signin.go) until they are a package.

// safeNext is where to go after signing in or up: a path of this site
// (given with or without the base path), or "".
func safeNext(next, base string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return ""
	}
	if base != "" && next != base && !strings.HasPrefix(next, base+"/") && !strings.HasPrefix(next, base+"?") {
		next = base + next
	}
	return next
}
