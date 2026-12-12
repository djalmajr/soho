package spawn

import "testing"

func TestCardNameShapeAccepted(t *testing.T) {
	for _, name := range []string{
		"pr692-smoke",
		"soh511-docs-impl",
		"soh511-docs-rev",
		"rel081-smoke-mac",
		"recon-scout-1",
		"soh427-impl",
		"soh427-impl-2",
	} {
		if got := NameOutsidePattern(name); got != "" {
			t.Errorf("NameOutsidePattern(%q)=%q, want silent", name, got)
		}
	}
}

func TestCardNameShapeStillWarns(t *testing.T) {
	for _, name := range []string{
		"worker",
		"implementer",
		"soh427",
		"SOH-427-impl",
		"soh427-implx",
		"soh427--impl",
		"soh427-impl-",
	} {
		if got := NameOutsidePattern(name); got == "" {
			t.Errorf("NameOutsidePattern(%q)=%q, want advisory", name, got)
		}
	}
}
