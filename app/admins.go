package app

import (
	"context"
	"net/http"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/runtime"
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

// adminLogin reports whether a login is an admin's (an owner's or one the
// Admins page added), with an account or not: kept as data by the admin
// package (DdAdmin).
func (a *App) adminLogin(ctx context.Context, login string) bool {
	h, err := a.Reg.Class("DdAdmin")
	if err != nil || login == "" {
		return false
	}
	_, err = h.First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("login", login)}})
	return err == nil
}

// publicBase is the site's public address, base path included: the server's
// base_url, or the request's own when it names none.
func (a *App) publicBase(rq *request) string {
	base := strings.TrimRight(a.cfg.BaseURL, "/")
	if base == "" {
		scheme := "http"
		if rq.r.TLS != nil || strings.EqualFold(rq.r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		base = scheme + "://" + rq.r.Host
	}
	if a.cfg.BasePath != "" && !strings.HasSuffix(base, a.cfg.BasePath) {
		base += a.cfg.BasePath
	}
	return base
}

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

// adminSection lets an admin into one of the server's own sections, or says
// why not. A GET by an admin whose authority does not reach it goes to the
// first section theirs does (a layout's Admin link may lead anywhere).
func (a *App) adminSection(rq *request, path string) (bool, error) {
	if rq.p == nil {
		return false, errStatus(http.StatusUnauthorized, "Please sign in first")
	}
	if rq.p.AdminAllowed(a.sectionLevel(path)) {
		return true, nil
	}
	if rq.p.Admin && rq.r.Method == http.MethodGet {
		for _, s := range a.sections {
			if s.URL != path && rq.p.AdminAllowed(s.Level) {
				http.Redirect(rq.w, rq.r, a.url(s.URL), http.StatusSeeOther)
				return false, nil
			}
		}
	}
	return false, errForbidden
}
