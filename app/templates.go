package app

import (
	"embed"
	"io/fs"
	"strings"
)

// The server's own pages: the templates of the admin pages it draws for services of
// its hosting, which the framework's HTML layer knows nothing of (webux.Options.Templates)
// — the DNS kept at Cloudflare (dns.go) and the edge's bot protection (protection.go).
// A theme replaces one with a file of its name.
//
//go:embed templates/*.html
var ownTemplates embed.FS

func serverTemplates() map[string]string {
	out := map[string]string{}
	files, _ := fs.Glob(ownTemplates, "templates/*.html")
	for _, f := range files {
		b, err := fs.ReadFile(ownTemplates, f)
		if err != nil {
			continue
		}
		out[strings.TrimSuffix(strings.TrimPrefix(f, "templates/"), ".html")] = string(b)
	}
	return out
}
