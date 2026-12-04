//go:build !unix

package backup

import "errors"

func freeBytes(string) (uint64, error) { return 0, errors.New("unsupported") }
