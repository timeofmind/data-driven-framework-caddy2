package app

import (
	"strings"
)

// Admins. The owners are the logins the server's configuration names
// (admins): always admins, of level 0, and not changed from inside the app,
// so nobody can be locked out. The others are kept in the app's own data by
// the framework's admin package (DdAdmin, its Admins page at adminsPath),
// so a change holds on every node at once. An account whose auth class
// marks it an admin (auth: admin) is one too, of level 1.
//
// A level is a number, and a lower number is more authority. A section of
// the admin area that names a level is for admins whose own level is lower
// than it (runtime.Principal.AdminAllowed); the same rule keeps the page
// itself: an admin adds, changes and removes only admins of less authority
// than their own, and gives no level but one below theirs. So an admin
// cannot remove themselves, their peers or an owner, and the last admin is
// never removed.
//
// Someone added who has an account is an admin at once. Anyone else is
// invited: they are an admin once they have signed up through their login
// link — an account made with that login any other way is not made one,
// since the login alone proves nothing.
//
// Every admin signs in through a login link of their own (adminlogin.go),
// made here: when an admin is added, and again whenever one is asked for.
// It is shown once to the admin who made it and mailed to its admin where
// the app can send mail.

const (
	// maxAdminLevel is the least authority an admin can be given.
	maxAdminLevel = 99
	// The levels the server's own sections ask for unless admin.yaml says
	// otherwise: keys and admins are for owners and level 1.
	servicesLevel = 2
	adminsLevel   = 2
)

// adminsPath is where the admin package's Admins page is.
const adminsPath = "/admin/admins"

// sectionLevel is the level the admin section a path is in asks for: the
// longest section it is under; 0 when it is in none, or the section is any
// admin's.
func (a *App) sectionLevel(path string) int {
	best, level := "", 0
	for _, s := range a.sections {
		if (path == s.URL || strings.HasPrefix(path, s.URL+"/")) && len(s.URL) > len(best) {
			best, level = s.URL, s.Level
		}
	}
	return level
}
