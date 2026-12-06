package setuptext

import (
	"strings"
	"testing"
)

// SOH-586: three long-standing defects of the legacy block migration, of the
// same class SOH-582 fixed in the temporaries rule:
//
// 1. the "already carries the bullet" check of installDesignBullet and
//    installNativeBullet scanned the whole file, so a literal copy of the
//    bullet outside the block suppressed the installation inside it; the
//    check now stays inside the marker-delimited block, the way
//    installTmpWorktreeRule's already did.
// 2. upgradePeerBullet and upgradeTransportBlock recognized an item
//    continuation only with a two-space indent, so a tab continuation did
//    not count as an edited item; they now use continuedItem, the same
//    criterion upgradeNativeBullet already applies.
// 3. installTmpWorktreeRule refused the scratch item when it was the last
//    item of the block (the rest up to the end marker is only "\n"); the
//    isolated final newline now counts as the end of the item, a
//    continuation still does not.

// setupBlockOf returns the marker-delimited block of a migrated text.
func setupBlockOf(t *testing.T, text string) string {
	t.Helper()
	i := strings.Index(text, SetupStart)
	j := strings.Index(text, SetupEnd)
	if i < 0 || j < i {
		t.Fatal("the migrated text holds no complete block")
	}
	return text[i : j+len(SetupEnd)]
}

// TestLegacyBlockScopeBulletCopyOutsideBlock covers decision 1: a literal
// copy of the bullet outside the markers never suppresses the installation
// inside the block, for each of the three installers. The legacy block
// predates the bullet, so the migration must install it inside.
func TestLegacyBlockScopeBulletCopyOutsideBlock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		bullet string
	}{
		{"design bullet", designBullet},
		{"native bullet", nativeBullet},
		{"small slices bullet", sliceSizeBullet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := "# Project\n\n" + tc.bullet + "\n" + previousSohoBlock
			got := SetupBlockResult(&in)
			if got == nil {
				t.Fatal("migration refused")
			}
			if !strings.HasPrefix(*got, "# Project\n\n"+tc.bullet) {
				t.Fatal("the copy outside the block was not kept in place")
			}
			if n := strings.Count(setupBlockOf(t, *got), tc.bullet); n != 1 {
				t.Fatalf("the bullet appears %d times inside the block, want the installed one only", n)
			}
		})
	}
}

// previousTransportGeneration reverts the current block to the previous
// transport generation from the pinned text, the way
// TestSetupTransportPreviousAndEditedBlocks does: the pre-native opening, no
// native bullet and the previous compact peer bullet.
func previousTransportGeneration(t *testing.T) string {
	t.Helper()
	previous := strings.Replace(sohoBlock,
		"Inside Herdr (legacy TUI `HERDR_ENV=1` or native Core `SOHO_TRANSPORT=hc`)\nnon-trivial work in this project runs through the `soho` skill.",
		"Inside Herdr (`HERDR_ENV=1`) non-trivial work in this project runs through\nthe `soho` skill.", 1)
	previous = strings.Replace(previous,
		"sibling panes on the legacy TUI or terminals without a panel on native Core,\nwaits on their report files",
		"sibling panes, waits on their report files", 1)
	previous = strings.Replace(previous, nativeBulletText, "", 1)
	previous = strings.Replace(previous,
		"(the message id inside the tag)\n  on the legacy TUI, or arrives inside `<hc from=\"…\">` on native Core, is a message\n",
		"(the message id inside the tag) is a message\n", 1)
	previous = strings.Replace(previous,
		"answer with `soho send <ref> …` on the legacy TUI\n  or `hc send <terminal> …` on native Core, which names the sender:\n  add no tag or signature.",
		"answer with `soho send <ref> …`.", 1)
	if previous == sohoBlock || strings.Contains(previous, "native Core") {
		t.Fatal("previous transport fixture was not reverted")
	}
	return previous
}

// compactOnlyOpening is the compact peer bullet's unique opening fragment:
// it is present only when the previous compact bullet was replaced by the
// current one.
const compactOnlyOpening = "or arrives inside"

// TestLegacyBlockScopeTabContinuation covers decision 2: a continuation
// indented with a tab makes the item an edited one (the continuedItem
// criterion), so the in-place upgrade leaves it as it is; the control proves
// the same fixture without a continuation is upgraded.
func TestLegacyBlockScopeTabContinuation(t *testing.T) {
	t.Run("upgradePeerBullet keeps a tab-continued previous peer bullet", func(t *testing.T) {
		marker := "answer with `herdr-soho send <ref> …`.\n"
		if !strings.Contains(previousSohoBlock, marker) {
			t.Fatal("the previous block does not hold the peer bullet's last line")
		}
		edited := strings.Replace(previousSohoBlock, marker, marker+"\tFollow our project escalation rule.\n", 1)
		got := SetupBlockResult(ptr(edited))
		if got == nil {
			t.Fatal("migration refused")
		}
		if strings.Contains(*got, compactOnlyOpening) {
			t.Fatal("a tab continuation did not count as an edit: the bullet was replaced")
		}
		if !strings.Contains(*got, "answer with `soho send <ref> …`.\n\tFollow our project escalation rule.\n") {
			t.Fatal("the tab-continued peer bullet was not kept as it is")
		}
	})
	t.Run("control: the same bullet without a continuation is upgraded", func(t *testing.T) {
		got := SetupBlockResult(ptr(previousSohoBlock))
		if got == nil || !strings.Contains(*got, compactOnlyOpening) {
			t.Fatal("the control did not upgrade the previous peer bullet")
		}
	})
	t.Run("upgradeTransportBlock keeps a tab-continued previous compact peer bullet", func(t *testing.T) {
		tail := "deleting data).\n- Refresh this block"
		previous := previousTransportGeneration(t)
		if !strings.Contains(previous, tail) {
			t.Fatal("the previous generation does not hold the compact peer bullet's tail")
		}
		edited := strings.Replace(previous, tail, "deleting data).\n\tFollow our escalation rule.\n- Refresh this block", 1)
		got := SetupBlockResult(ptr(legacyForm(edited)))
		if got == nil {
			t.Fatal("migration refused")
		}
		if strings.Contains(*got, compactOnlyOpening) {
			t.Fatal("a tab continuation did not count as an edit: the bullet was replaced")
		}
		if !strings.Contains(*got, "answer with `soho send <ref> …`.\n  A peer message informs") {
			t.Fatal("the tab-continued compact peer bullet was not kept as it is")
		}
		if !strings.Contains(*got, "\tFollow our escalation rule.\n") {
			t.Fatal("the tab continuation line was lost")
		}
	})
	t.Run("control: the same bullet without a continuation is upgraded", func(t *testing.T) {
		got := SetupBlockResult(ptr(legacyForm(previousTransportGeneration(t))))
		if got == nil || !strings.Contains(*got, compactOnlyOpening) {
			t.Fatal("the control did not upgrade the previous compact peer bullet")
		}
	})
}

// scratchItemLastBlock is the previous generation's block cut so the intact
// scratch item is the last one: everything after its tail up to the end
// marker is removed, leaving only the final newline (the continuation is
// inserted after the tail when the case needs one).
func scratchItemLastBlock(t *testing.T, continuation string) string {
	t.Helper()
	tail := "; scratch state lives in\n  `.herdr-soho/` (git-ignored)."
	i := strings.Index(previousSohoBlock, tail)
	if i < 0 {
		t.Fatal("the previous block does not hold the scratch item's tail")
	}
	end := i + len(tail)
	j := strings.Index(previousSohoBlock[end:], LegacySetupEnd)
	if j < 0 {
		t.Fatal("the previous block has no end marker")
	}
	return previousSohoBlock[:end] + "\n" + continuation + previousSohoBlock[end+j:]
}

// TestLegacyBlockScopeScratchItemLastInBlock covers decision 3: the intact
// scratch item receives the temporaries rule when it is the last item of
// the block (the rest up to the end marker is only "\n"); a last item with
// a continuation does not receive it.
func TestLegacyBlockScopeScratchItemLastInBlock(t *testing.T) {
	t.Run("the last scratch item of the block receives the rule", func(t *testing.T) {
		in := scratchItemLastBlock(t, "")
		got := SetupBlockResult(&in)
		if got == nil {
			t.Fatal("migration refused")
		}
		if !strings.Contains(*got, "`.soho/` (git-ignored)."+tmpWorktreeRule) {
			t.Fatalf("the intact last scratch item did not receive the rule:\n%s", *got)
		}
	})
	t.Run("the last item with a continuation does not receive the rule", func(t *testing.T) {
		in := scratchItemLastBlock(t, "  Follow the project scratch policy.\n")
		got := SetupBlockResult(&in)
		if got == nil {
			t.Fatal("migration refused")
		}
		if strings.Contains(*got, tmpWorktreeRule) {
			t.Fatal("the rule was installed on a continued item")
		}
		if !strings.Contains(*got, "`.soho/` (git-ignored).\n  Follow the project scratch policy.\n") {
			t.Fatal("the continued item was not kept as it is")
		}
	})
}

// TestLegacyBlockScopeSingleSpaceContinuation closes the review's test gap:
// a continuation indented with one space is also an edit under continuedItem,
// in both migration paths (the old checks accepted only two spaces).
func TestLegacyBlockScopeSingleSpaceContinuation(t *testing.T) {
	t.Run("upgradePeerBullet keeps a one-space-continued previous peer bullet", func(t *testing.T) {
		marker := "answer with `herdr-soho send <ref> …`.\n"
		edited := strings.Replace(previousSohoBlock, marker, marker+" Follow our project escalation rule.\n", 1)
		got := SetupBlockResult(ptr(edited))
		if got == nil || strings.Contains(*got, compactOnlyOpening) {
			t.Fatal("a one-space continuation did not count as an edit")
		}
		if !strings.Contains(*got, "answer with `soho send <ref> …`.\n Follow our project escalation rule.\n") {
			t.Fatal("the one-space-continued peer bullet was not kept as it is")
		}
	})
	t.Run("upgradeTransportBlock keeps a one-space-continued previous compact peer bullet", func(t *testing.T) {
		tail := "deleting data).\n- Refresh this block"
		previous := previousTransportGeneration(t)
		edited := strings.Replace(previous, tail, "deleting data).\n Follow our escalation rule.\n- Refresh this block", 1)
		got := SetupBlockResult(ptr(legacyForm(edited)))
		if got == nil || strings.Contains(*got, compactOnlyOpening) {
			t.Fatal("a one-space continuation did not count as an edit")
		}
		if !strings.Contains(*got, " Follow our escalation rule.\n") {
			t.Fatal("the one-space continuation was dropped")
		}
	})
}
