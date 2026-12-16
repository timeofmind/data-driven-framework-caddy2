package app

import "net/http"

// Guests are the framework's (web-ux guest.go): a visitor's first row where
// guests may makes them one, signing in brings their rows to the account.

// requireAccount is requireLogin for what a guest may not do: their own
// page, their feed.
func (a *App) requireAccount(rq *request) error {
	if !rq.p.SignedIn() {
		return errStatus(http.StatusUnauthorized, "Please sign in first")
	}
	return nil
}
