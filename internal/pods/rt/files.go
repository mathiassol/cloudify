package rt

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Pods can write some of the folders the server reads and writes as root
// (volumes, a sandbox pod's log folder, the console pipe's folder). A pod
// may put a symbolic link there, so the server must not follow links in
// them: these helpers refuse to.

// ErrNotRegular is returned for a path that is not a plain file.
var ErrNotRegular = errors.New("not a regular file")

// OpenNoFollow opens a file that must be a regular file, refusing a
// symbolic link in its place (and not blocking on a named pipe).
func OpenNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(path, flag|oNoFollow|oNonBlock, perm)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}
	return f, nil
}

// ReadRegular reads a regular file inside root (a named pipe the pod left
// there would block the read forever).
func ReadRegular(root *os.Root, name string) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|oNonBlock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	return io.ReadAll(f)
}

// ErrNotPipe is returned by OpenPipe for a path that is not a named pipe.
var ErrNotPipe = errors.New("not a named pipe")

// OpenPipe opens a named pipe for writing without blocking (it fails with
// ENXIO while nobody reads). A link or anything else in its place is
// refused with ErrNotPipe.
func OpenPipe(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|oNoFollow|oNonBlock, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s: %w", path, ErrNotPipe)
	}
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || fi.Mode().Type() != os.ModeNamedPipe {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, ErrNotPipe)
	}
	return f, nil
}

// AppendFile appends src's content to dst; neither may be a link.
func AppendFile(dst, src string) error {
	in, err := OpenNoFollow(src, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := OpenNoFollow(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// Installed reports whether the install marker is in a volume folder.
func Installed(volDir string) bool {
	_, err := os.Lstat(filepath.Join(volDir, InstalledMarker))
	return err == nil
}

// WriteInstalledMarker writes the install marker into a volume folder,
// replacing whatever the pod put under that name.
func WriteInstalledMarker(volDir string, content []byte) error {
	root, err := os.OpenRoot(volDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(InstalledMarker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// O_EXCL: a link put there in the meantime is not followed.
	f, err := root.OpenFile(InstalledMarker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
