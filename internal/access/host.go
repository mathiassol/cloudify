package access

import "time"

// account is a login account on a server.
type account struct {
	Name string
	Home string
	UID  int
	GID  int
}

// host is what the module needs from the server it runs on.
type host interface {
	supported() bool
	accounts() []account
	readKeys(a account) (string, error)
	writeKeys(a account, content string) error
	// sshdConfig returns `sshd -T` output ("" when sshd is not installed).
	sshdConfig() (string, error)
	// authLog returns sshd log lines since t (journalctl short-iso format).
	authLog(since time.Time, pattern string) (string, error)
	// setPasswordLogin installs or removes the drop-in that turns off
	// password logins, validates the config and reloads sshd.
	setPasswordLogin(disabled bool) (changed bool, err error)
}
