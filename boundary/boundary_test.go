// Package boundary holds the check that the handler reaches no listener
// except through the framework's routing layer.
package boundary_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The routing layer is the only way data moves between parts of the
// framework (the framework's docs/routing-layer-design.md). The handler is a
// part like any other: it may register listener types (a blank import, which
// runs the type's registration and gives the handler nothing to call), and
// nothing more. A package of the listeners repository named in an import,
// or the framework's layer/internal, is the handler talking to a listener
// directly. The fix is to put what it says on the layer, never to widen this.
const (
	module    = "github.com/timeofmind/data-driven-framework-caddy2"
	listeners = "github.com/timeofmind/data-driven-framework-listeners/"
	sealed    = "github.com/timeofmind/data-driven-framework-go/layer/internal/"
)

func TestOnlyTheLayerReachesAListener(t *testing.T) {
	out, err := exec.Command("go", "list", "-e", "-f", `{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}} {{end}}`, module+"/...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, file := range strings.Fields(string(out)) {
		imports, err := fileImports(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range imports {
			if im.blank && strings.HasPrefix(im.path, listeners) {
				continue // registers a listener type: nothing to call
			}
			if strings.HasPrefix(im.path, listeners) || strings.HasPrefix(im.path, sealed) {
				t.Errorf("%s imports %s: only the routing layer reaches a listener", strings.TrimPrefix(file, rootDir(t)+"/"), im.path)
			}
		}
	}
}

// The handler is a host (the framework's app-features-as-yaml.md, H5): it
// loads the app, opens its node and mounts the framework's server. It asks
// no outside service itself (that is a listener's, through the layer),
// writes no routing (the app's and its packages' are the framework's to
// lay), and has no page or template of its own (every page is the app's or
// a package's).
func TestTheHandlerIsAHost(t *testing.T) {
	out, err := exec.Command("go", "list", "-e", "-f", `{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}} {{end}}`, module+"/...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	root := rootDir(t)
	outbound := regexp.MustCompile(`(^|[^A-Za-z0-9_])http\.(Client\b|DefaultClient|Get\(|Post\(|PostForm\(|Head\(|NewRequest)`)
	for _, file := range strings.Fields(string(out)) {
		rel := strings.TrimPrefix(file, root+"/")
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if w := outbound.FindString(string(src)); w != "" {
			t.Errorf("%s uses %s: an outside service is a listener's, asked through the layer", rel, strings.TrimSpace(w))
		}
		imports, err := fileImports(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range imports {
			if im.path == "github.com/timeofmind/data-driven-framework-go/routing" {
				t.Errorf("%s imports the routing package: the handler writes no routing", rel)
			}
		}
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(path, root+"/")
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == ".git") {
			return filepath.SkipDir
		}
		if _, err := os.Stat(filepath.Join(path, "app.yaml")); d.IsDir() && err == nil {
			return filepath.SkipDir // an app the tests or the load test run: its pages are its own
		}
		if d.IsDir() && (d.Name() == "templates" || d.Name() == "pages") {
			t.Errorf("%s: the handler has no pages or templates of its own", rel)
		}
		if !d.IsDir() && (strings.HasSuffix(path, ".html") || strings.HasSuffix(path, ".tmpl")) {
			t.Errorf("%s: the handler has no template of its own", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
