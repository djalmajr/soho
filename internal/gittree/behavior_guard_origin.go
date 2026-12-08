package gittree

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/jsonjs"
)

// guardOriginKey is the dispatch sidecar field that binds a worktree
// instance marker to the exact snapshot it describes.
const guardOriginKey = "git_worktree_origin"

// guardOriginMarkerRE is the only accepted marker shape, matching the
// SOH-643 helper: 32 random bytes as lowercase hex.
var guardOriginMarkerRE = regexp.MustCompile(`^[a-f0-9]{64}$`)

// guardOriginDigestRE is the only accepted baseline digest shape: one
// SHA-256 as lowercase hex.
var guardOriginDigestRE = regexp.MustCompile(`^[a-f0-9]{64}$`)

// guardSnapshotDigest returns the digest binding the exact absolute worktree
// path, the full lowercase commit and the complete snapshot, in that order.
// The ordered array is serialized by jsonjs so the digest covers one exact
// spelling of each part. A missing, oversized or malformed part supplies no
// digest: the path must be absolute, the head must match the existing full Git
// ID rule in lowercase, and every snapshot entry must be a string (an empty
// object is a complete empty snapshot).
func guardSnapshotDigest(tree, head string, snapshot *jsonjs.Object) (string, bool) {
	if !filepath.IsAbs(tree) {
		return "", false
	}
	if !diffHeadRE.MatchString(head) || head != strings.ToLower(head) {
		return "", false
	}
	if snapshot == nil {
		return "", false
	}
	if len(jsonjs.Stringify(snapshot))+1 > SnapshotMaxBytes {
		return "", false
	}
	for _, name := range snapshot.Keys() {
		value, _ := snapshot.Get(name)
		if _, ok := value.(string); !ok {
			return "", false
		}
	}
	sum := sha256.Sum256([]byte(jsonjs.Stringify([]any{tree, head, snapshot})))
	return hex.EncodeToString(sum[:]), true
}

// BindGuardSnapshotOrigin records the worktree origin on fresh snapshot
// fields: the per-instance marker and the digest of the fields' own tree,
// head and snapshot. It never leaves a stale origin behind: an existing
// origin is removed first, and nothing is attached unless every part binds.
func BindGuardSnapshotOrigin(fields *jsonjs.Object, marker string) {
	if fields == nil {
		return
	}
	fields.Delete(guardOriginKey)
	if !guardOriginMarkerRE.MatchString(marker) {
		return
	}
	tree, ok := stringField(fields, "git_tree")
	if !ok {
		return
	}
	head, ok := stringField(fields, "git_head")
	if !ok {
		return
	}
	value, ok := fields.Get("git_snapshot")
	if !ok {
		return
	}
	snapshot, ok := value.(*jsonjs.Object)
	if !ok {
		return
	}
	digest, ok := guardSnapshotDigest(tree, head, snapshot)
	if !ok {
		return
	}
	fields.Set(guardOriginKey, jsonjs.O("marker", marker, "baseline_sha256", digest))
}

// ClearGuardSnapshotOrigin removes the worktree origin from fields, leaving
// every other field exactly as it is.
func ClearGuardSnapshotOrigin(fields *jsonjs.Object) {
	if fields == nil {
		return
	}
	fields.Delete(guardOriginKey)
}

// guardOriginBinding reports whether one recorded origin binds exactly tree,
// head and snapshot. A shape-valid marker alone is never proof: the digest
// must equal the one computed from the other three parts.
func guardOriginBinding(origin *jsonjs.Object, tree, head string, snapshot *jsonjs.Object) bool {
	if origin == nil {
		return false
	}
	marker, ok := stringField(origin, "marker")
	if !ok || !guardOriginMarkerRE.MatchString(marker) {
		return false
	}
	digest, ok := stringField(origin, "baseline_sha256")
	if !ok || !guardOriginDigestRE.MatchString(digest) {
		return false
	}
	expected, ok := guardSnapshotDigest(tree, head, snapshot)
	return ok && digest == expected
}

// guardSnapshotOrigin is the package-private reader: it returns the sidecar's
// recorded origin only when it binds the parsed tree and head to the loaded
// snapshot. Stale, mixed or marker-only records are unavailable.
func guardSnapshotOrigin(o *jsonjs.Object, snapshot *jsonjs.Object) (*jsonjs.Object, bool) {
	if o == nil || snapshot == nil {
		return nil, false
	}
	value, ok := o.Get(guardOriginKey)
	if !ok {
		return nil, false
	}
	origin, ok := value.(*jsonjs.Object)
	if !ok {
		return nil, false
	}
	tree, ok := stringField(o, "git_tree")
	if !ok {
		return nil, false
	}
	head, ok := stringField(o, "git_head")
	if !ok {
		return nil, false
	}
	if !guardOriginBinding(origin, tree, head, snapshot) {
		return nil, false
	}
	return origin, true
}

// guardPersistedOrigin returns the origin carried by fields only when it binds
// the snapshot being installed to the sidecar's persisted tree and head, which
// may predate the new fields. Any mismatch omits the proof.
func guardPersistedOrigin(o *jsonjs.Object, snapshot any, fields *jsonjs.Object) (*jsonjs.Object, bool) {
	if o == nil || fields == nil {
		return nil, false
	}
	value, ok := fields.Get(guardOriginKey)
	if !ok {
		return nil, false
	}
	origin, ok := value.(*jsonjs.Object)
	if !ok {
		return nil, false
	}
	installed, ok := snapshot.(*jsonjs.Object)
	if !ok {
		return nil, false
	}
	tree, ok := stringField(o, "git_tree")
	if !ok {
		return nil, false
	}
	head, ok := stringField(o, "git_head")
	if !ok {
		return nil, false
	}
	if !guardOriginBinding(origin, tree, head, installed) {
		return nil, false
	}
	return origin, true
}
