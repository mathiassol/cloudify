//go:build !linux

package access

import (
	"errors"
	"time"
)

type otherHost struct{}

func newHost() host { return otherHost{} }

func (otherHost) supported() bool                  { return false }
func (otherHost) accounts() []account              { return nil }
func (otherHost) readKeys(account) (string, error) { return "", nil }
func (otherHost) writeKeys(account, string) error  { return errors.New("not supported on this OS") }
func (otherHost) sshdConfig() (string, error)      { return "", nil }
func (otherHost) authLog(time.Time, string) (string, error) {
	return "", nil
}
func (otherHost) setPasswordLogin(bool) (bool, error) {
	return false, errors.New("not supported on this OS")
}
