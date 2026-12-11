//go:build !linux

package edge

import "errors"

func applyDNAT([]dnatRule) error { return errors.New("kernel forwarding requires Linux") }
