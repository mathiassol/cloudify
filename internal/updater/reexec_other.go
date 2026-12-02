//go:build !linux

package updater

import "errors"

func reexec(string) error { return errors.New("restart requires Linux") }
