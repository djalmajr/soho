// Package app is the fixture's product package: it imports the
// replaced path (whose Dir is under tear/, the F1.1 violation) and the
// tearx sibling (whose Dir is not, the F1.3 control). The gate must
// refuse the first import and accept the second.
package app

import (
	"example.com/tearlib"
	"example.com/tearreplace/tearx"
)

// Value names what the product links.
func Value() string { return tearlib.Value + tearx.Value }
