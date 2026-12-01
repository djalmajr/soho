package workerexit

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
)

// legacyProofVersion identifies records that carry creation-time proof for
// the leaves this package owns. It is optional on the record: records without
// it predate this design and remain decodable, and are never silently
// adopted — they are classified as unproven. Version 2 added the proof
// directory token: dev:inode alone cannot survive inode reuse, so a record
// that does not pin a token inside the proof directory (every record of an
// earlier version) is never a positive match.
const legacyProofVersion = 2

// legacyProofDirName is the fixed private subdirectory inside the owned
// launch root that anchors every proof link. It is never recursed: cleanup
// removes only the known proof links, the token leaf and the directory
// itself.
const legacyProofDirName = ".proof"

// legacyProofTokenName is the fixed leaf inside the private proof directory
// where the producer writes a crypto/rand token at preparation. A later
// identity check requires BOTH the recorded dev:inode of the proof directory
// and this exact token: a same-name replacement that reuses the freed inode
// cannot present the token the original held.
const legacyProofTokenName = "root-token"

// legacyProofTokenBytes is the entropy of the generated token; it is stored
// hex-encoded, so the leaf carries twice as many bytes.
const legacyProofTokenBytes = 16

// legacyProofTokenMaxBytes bounds every read of the token leaf. The token
// file is untrusted input: anything longer than this is refused, never
// adopted, no matter what it contains.
const legacyProofTokenMaxBytes = 128

// legacyClaimMarkerName is the fixed name of the exclusive marker the
// supervisor creates inside the claim directory. The marker is the anchored
// proof for the claim directory itself, since directories cannot be
// hard-linked.
const legacyClaimMarkerName = "marker"

// legacyProofLeafNames maps every owned leaf to the fixed name of the proof
// link created for it. Names are derived only from this allowlist, never
// from a caller-supplied string.
var legacyProofLeafNames = map[string]string{
	legacyGeminiLaunchFile:  "launcher",
	"gemini":                "gemini",
	SocketFile:              "socket",
	LegacyChildIdentityFile: "child-identity",
	ReceiptFile:             "receipt",
	LegacyCompletionFile:    "completion",
	claimName:               "claim-marker",
}

// legacyProofName derives the proof link name for an owned leaf. The second
// return value is false for anything outside the allowlist.
func legacyProofName(leaf string) (string, bool) {
	name, ok := legacyProofLeafNames[leaf]
	return name, ok
}

// legacyProofRoot opens the owned launch root for descriptor-scoped proof
// operations. It only verifies the root; a missing or mismatched proof
// directory is the caller's refusal.
func legacyProofRoot(root string) (*os.Root, error) {
	clean, err := checkRoot(root)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(clean)
	if err != nil {
		return nil, ErrUnavailable
	}
	return dir, nil
}

// legacyProofDirInfo verifies the private proof directory at the root. The
// identity recorded from preparation is compared by the caller.
func legacyProofDirInfo(root string) (os.FileInfo, error) {
	clean, err := checkRoot(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Join(clean, legacyProofDirName))
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 ||
		info.Mode().Perm() != 0o700 || !owned(info) {
		return nil, ErrUnavailable
	}
	return info, nil
}

// legacyWriteProofToken pins a fresh crypto/rand token inside the verified
// private proof directory and returns it for the launch record. The leaf is
// created exclusive with the producer's descriptor held through
// verification: only the exact inode this call created is ever removed on
// failure, and a foreign or swapped leaf is left untouched.
func legacyWriteProofToken(root string) (string, error) {
	if _, err := legacyProofDirInfo(root); err != nil {
		return "", err
	}
	entropy := make([]byte, legacyProofTokenBytes)
	if _, err := rand.Read(entropy); err != nil {
		return "", ErrUnavailable
	}
	token := hex.EncodeToString(entropy)
	dir, err := legacyProofRoot(root)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	path := legacyProofDirName + "/" + legacyProofTokenName
	f, err := dir.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", ErrUnavailable
	}
	created, statErr := f.Stat()
	_, writeErr := f.Write([]byte(token))
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || closeErr != nil {
		if created != nil {
			if after, err := dir.Lstat(path); err == nil && os.SameFile(created, after) {
				_ = dir.Remove(path)
			}
		}
		return "", ErrUnavailable
	}
	after, err := dir.Lstat(path)
	if err != nil || !os.SameFile(created, after) {
		return "", ErrUnavailable
	}
	return token, nil
}

// legacyProofTokenMatches reports whether the still-open proof directory
// under dir carries the exact token the record pinned at preparation. The
// token leaf is untrusted input: a symlink or any other non-regular leaf, a
// wrong mode or owner, a size outside its bounds, or a leaf that changes
// under the read is refused — never adopted. A record without a token is
// never a positive match.
func legacyProofTokenMatches(dir *os.Root, expected string) bool {
	if expected == "" || len(expected) > legacyProofTokenMaxBytes {
		return false
	}
	path := legacyProofDirName + "/" + legacyProofTokenName
	info, err := dir.Lstat(path)
	// IsRegular excludes the symlink: a token symlink is refused outright.
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !owned(info) ||
		info.Size() <= 0 || info.Size() > legacyProofTokenMaxBytes {
		return false
	}
	f, err := dir.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(f, legacyProofTokenMaxBytes+1))
	if err != nil || len(body) != int(info.Size()) || len(body) > legacyProofTokenMaxBytes {
		return false
	}
	after, err := dir.Lstat(path)
	if err != nil || !os.SameFile(info, after) {
		return false
	}
	return string(body) == expected
}

// legacyEnsureProofDir creates the private proof directory with the same
// atomic-mkdir-as-claim pattern as the root's claim directory. A pre-existing
// directory is refused, never used: the launch root is a fresh allocation.
func legacyEnsureProofDir(root string) (*os.Root, error) {
	clean, err := checkRoot(root)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(clean, legacyProofDirName)
	if err := os.Mkdir(path, 0o700); err != nil {
		// A pre-existing proof directory is never adopted.
		return nil, ErrUnavailable
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 ||
		info.Mode().Perm() != 0o700 || !owned(info) {
		return nil, ErrUnavailable
	}
	dir, err := os.OpenRoot(clean)
	if err != nil {
		return nil, ErrUnavailable
	}
	return dir, nil
}

// legacyLinkProof creates the allowlisted proof link for an anchored leaf
// and verifies that BOTH the pathname and the link carry the expected inode
// the producer created. The expected FileInfo is the producer's fd Stat (for a
// regular leaf whose fd is open) or the verified Lstat for a symlink or socket,
// which have no regular fd; the caller holds it across the whole operation.
// The proof link is left behind rather than removed when a check fails: it is
// the safe-cleanup anchor, never a claim over another leaf.
func legacyLinkProof(dir *os.Root, oldname, name string, expected os.FileInfo) error {
	if expected == nil {
		return ErrUnavailable
	}
	before, err := dir.Lstat(oldname)
	if err != nil || !os.SameFile(before, expected) {
		return ErrUnavailable
	}
	proofPath := legacyProofDirName + "/" + name
	if _, err := dir.Lstat(proofPath); err == nil {
		// A stale proof link must never be adopted over a different inode.
		return ErrUnavailable
	}
	if err := dir.Link(oldname, proofPath); err != nil {
		return ErrUnavailable
	}
	after, err := dir.Lstat(oldname)
	if err != nil || !os.SameFile(after, expected) {
		return ErrUnavailable
	}
	proofInfo, err := dir.Lstat(proofPath)
	if err != nil || !os.SameFile(proofInfo, expected) {
		return ErrUnavailable
	}
	return nil
}

// legacyLinkProofLeaf derives the old name and proof link name for an owned
// leaf from the allowlist. Only owned leaves can produce a proof link.
func legacyLinkProofLeaf(dir *os.Root, leaf string, expected os.FileInfo) error {
	name, ok := legacyProofName(leaf)
	if !ok {
		return ErrUnavailable
	}
	old := leaf
	if leaf == claimName {
		old = claimName + "/" + legacyClaimMarkerName
	}
	return legacyLinkProof(dir, old, name, expected)
}

// legacyVerifyProofPair checks the paired proof for an owned leaf: the proof
// link must exist inside the private proof directory and carry the same
// inode as the anchored object, in addition to the type/mode/owner check
// the caller has already run.
func legacyVerifyProofPair(dir *os.Root, leaf string) error {
	name, ok := legacyProofName(leaf)
	if !ok {
		return ErrUnavailable
	}
	old := leaf
	if leaf == claimName {
		old = claimName + "/" + legacyClaimMarkerName
	}
	leafInfo, err := dir.Lstat(old)
	if err != nil {
		return ErrUnavailable
	}
	proofInfo, err := dir.Lstat(legacyProofDirName + "/" + name)
	if err != nil || !os.SameFile(leafInfo, proofInfo) {
		return ErrUnavailable
	}
	return nil
}

// legacyLinkLeaf creates the proof link for an owned leaf in the proof
// directory and verifies the pairing. It is used by producers; controller
// reads never link leaves.
func legacyLinkLeaf(root, leaf string, expected os.FileInfo) error {
	dir, err := legacyProofRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return legacyLinkProofLeaf(dir, leaf, expected)
}

// legacyLinkCompletionTemp links the exclusive completion temp into the proof
// directory under the allowlisted completion proof name. The proof is left
// behind when the publication fails so cleanup can still distinguish the
// original inode from a replacement: it never qualifies another public leaf.
func legacyLinkCompletionTemp(root string, tmpBase string, expected os.FileInfo) error {
	dir, err := legacyProofRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	name, ok := legacyProofName(LegacyCompletionFile)
	if !ok {
		return ErrUnavailable
	}
	return legacyLinkProof(dir, tmpBase, name, expected)
}

// legacyLinkTempProof links a proven exclusive temp into the proof directory
// under an allowlisted proof name, and verifies the pairing.
func legacyLinkTempProof(root, tmpBase, name string, expected os.FileInfo) error {
	dir, err := legacyProofRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return legacyLinkProof(dir, tmpBase, name, expected)
}

// legacyRemoveProofLink drops a stale proof link only when it still pins
// the exact inode the producer created; a stale or foreign proof link is
// left untouched. It returns false when the link could not or should not be
// removed.
func legacyRemoveProofLink(dir *os.Root, name string, expected os.FileInfo) bool {
	if expected == nil {
		return false
	}
	proofInfo, err := dir.Lstat(legacyProofDirName + "/" + name)
	if err != nil || !os.SameFile(proofInfo, expected) {
		return false
	}
	return dir.Remove(legacyProofDirName+"/"+name) == nil
}

// legacyClaimMarker creates the exclusive marker inside the claim directory
// and anchors it in the proof directory. The marker is created exclusive,
// verified through the producer's own descriptor, and only the exact inode is
// ever removed on failure.
func legacyClaimMarker(dir string) (os.FileInfo, error) {
	root, err := legacyProofRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := claimName + "/" + legacyClaimMarkerName
	if _, err := root.Lstat(path); err == nil {
		return nil, ErrUnavailable
	}
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, ErrUnavailable
	}
	_, writeErr := file.Write([]byte("claim-marker\n"))
	info, statErr := file.Stat()
	proofErr := error(nil)
	if writeErr == nil && statErr == nil {
		proofErr = legacyLinkProof(root, path, legacyProofLeafNames[claimName], info)
	}
	closeErr := file.Close()
	if writeErr != nil || statErr != nil || closeErr != nil || proofErr != nil {
		// Remove only the marker the producer created; a swapped or foreign
		// marker is left untouched. The proof link is never removed.
		if info != nil {
			if after, err := root.Lstat(path); err == nil && os.SameFile(info, after) {
				_ = root.Remove(path)
			}
		}
		return nil, ErrUnavailable
	}
	return info, nil
}

// legacyClaimMarkerRelease removes the marker only when it is still the exact
// inode the producer created, and drops the now-stale proof link. A swapped
// marker is preserved and the release reports the claim as not clean.
func legacyClaimMarkerRelease(dir string, info os.FileInfo) {
	root, err := legacyProofRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	path := claimName + "/" + legacyClaimMarkerName
	if after, err := root.Lstat(path); err == nil && info != nil && os.SameFile(info, after) {
		_ = root.Remove(path)
	}
	// Drop the stale claim-proof link only while it still pins the exact
	// marker inode; a swapped marker leaves its proof untouched.
	_ = legacyRemoveProofLink(root, legacyProofLeafNames[claimName], info)
}
