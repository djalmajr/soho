package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-255: canonical (project-mode) setup creates the project's
// VALIDATION.md from the skill's shipped template when the file is
// missing, and never overwrites what is already there. An existing
// regular file (even an empty one) is left silently; a link, a directory
// or any other non-regular entry is left alone with one warning, and a
// link is never followed. `--local` setup never calls this: a fork is
// not the owner's repository.

func validationFilePath(root string) string {
	return filepath.Join(root, "VALIDATION.md")
}

func validationTemplatePath(env platform.Env) string {
	return filepath.Join(platform.SkillDir(env), "templates", "VALIDATION.md")
}

// validationTemplateReadable reports whether the skill's template is a
// non-empty regular file setup could copy from.
func validationTemplateReadable(env platform.Env) bool {
	info, err := os.Stat(validationTemplatePath(env))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// validationWouldCreate reports whether a setup run at root would create
// VALIDATION.md: no entry there yet, and a readable template to copy.
func validationWouldCreate(root string, env platform.Env) bool {
	if _, err := os.Lstat(validationFilePath(root)); err == nil {
		return false
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return validationTemplateReadable(env)
}

func warnValidationBlocked(target, kind string) {
	core.Warn(fmt.Sprintf("%s is a %s: left untouched; remove it and run setup again to create VALIDATION.md from the template", target, kind), "", "setup")
}

// validationFileWrite is the single write of the template bytes. A test
// overrides it to inject a failing write and prove the partial file is
// removed (the pattern of writeSharedExcludeAt).
var validationFileWrite = func(f *os.File, data []byte) (int, error) {
	return f.Write(data)
}

// warnValidationWriteFailed removes the partial file this call created
// (the O_EXCL create proved ownership) so the next setup does not keep a
// truncated copy forever, then warns. The "left absent" claim is made
// only when the removal succeeded.
func warnValidationWriteFailed(target, template string, err error) {
	if removeErr := os.Remove(target); removeErr != nil {
		core.Warn(fmt.Sprintf("could not create %s from the template at %s: %s (removing the partial file failed: %s)", target, template, err, removeErr), "", "setup")
		return
	}
	core.Warn(fmt.Sprintf("could not create %s from the template at %s: %s (VALIDATION.md left absent)", target, template, err), "", "setup")
}

// ensureValidationFile creates <root>/VALIDATION.md from the shipped
// template when no entry exists there, prints one line saying so, and
// otherwise leaves the entry untouched.
func ensureValidationFile(root string, env platform.Env) {
	target := validationFilePath(root)
	info, err := os.Lstat(target)
	if err == nil {
		if info.Mode().IsRegular() {
			return
		}
		kind := "non-regular file"
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			kind = "symbolic link"
		case info.IsDir():
			kind = "directory"
		}
		warnValidationBlocked(target, kind)
		return
	}
	if !errors.Is(err, fs.ErrNotExist) {
		core.Warn(fmt.Sprintf("could not inspect %s: %s (VALIDATION.md left absent)", target, err), "", "setup")
		return
	}
	template := validationTemplatePath(env)
	data, err := platform.ReadRegularFile(template)
	if err != nil || len(data) == 0 {
		if err == nil {
			err = errors.New("empty template")
		}
		core.Warn(fmt.Sprintf("could not read the VALIDATION.md template at %s: %s (VALIDATION.md left absent)", template, err), "", "setup")
		return
	}
	// O_CREATE|O_EXCL is the no-overwrite guarantee: an entry that
	// appears between the check above and this create (a regular file,
	// a link, a directory) refuses the create instead of being
	// written through, and the refusal leaves it untouched.
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return
		}
		core.Warn(fmt.Sprintf("could not create %s from the template at %s: %s (VALIDATION.md left absent)", target, template, err), "", "setup")
		return
	}
	if _, err := validationFileWrite(file, data); err != nil {
		_ = file.Close()
		warnValidationWriteFailed(target, template, err)
		return
	}
	if err := file.Close(); err != nil {
		warnValidationWriteFailed(target, template, err)
		return
	}
	_, _ = fmt.Fprintf(platform.Stdout, "created: %s\n", target)
}

// planValidationFile lists the VALIDATION.md step in a setup plan without
// doing it: a creation line when the file is missing and the template is
// readable, and a no-change line for every entry already there.
func planValidationFile(root string, env platform.Env) {
	target := validationFilePath(root)
	if _, err := os.Lstat(target); err == nil || !errors.Is(err, fs.ErrNotExist) {
		_, _ = fmt.Fprintf(platform.Stdout, "# no change: %s\n", target)
		return
	}
	if validationTemplateReadable(env) {
		_, _ = fmt.Fprintf(platform.Stdout, "# would create: %s\n", target)
		return
	}
	_, _ = fmt.Fprintf(platform.Stdout, "# no change: %s\n", target)
}
