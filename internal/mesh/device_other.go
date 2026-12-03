//go:build !linux

package mesh

import (
	"errors"
	"log/slog"

	"golang.zx2c4.com/wireguard/device"
)

func startDevice(*magicBind, string, *slog.Logger) (*device.Device, error) {
	return nil, errors.New("the mesh requires Linux")
}
