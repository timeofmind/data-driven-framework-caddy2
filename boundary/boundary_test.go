// Package boundary holds the check that the handler reaches no listener
// except through the framework's routing layer.
package boundary_test

import (
	"os/exec"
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
