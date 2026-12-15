package app

import "github.com/timeofmind/data-driven-framework-go/schema"

// These tests' models predate the framework's refusal of counts, sums and
// links read with a record: they are loaded as legacy ones.
func init() { schema.AssumeLegacy = true }
