package app

// The listener types the handler gives its own pages to, by the name a
// routing gives them: a routing names a type the same way.
const (
	googleType = "google"
	signinType = "signin" // the signin package's page

	mailserviceType = "mailservice"
	paymentType     = "payment"
)
