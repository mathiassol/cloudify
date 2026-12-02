//go:build !linux

package edge

import "errors"

type dnatRule struct {
	Proto  string
	Port   int
	PodIP  string
	PodPrt int
}

func applyDNAT([]dnatRule) error { return errors.New("kernel forwarding requires Linux") }
