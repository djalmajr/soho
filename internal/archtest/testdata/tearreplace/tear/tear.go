// Package tearlib stands in for the module's test-only tear/ tree: the
// fixture's replace points the import path example.com/tearlib at this
// nested-module directory, so its Dir sits under the fixture root's
// tear/ tree while its import path matches no tear predicate.
package tearlib

// Value marks the package as test-only infrastructure.
const Value = "tearlib"
