//go:build !linux

package hostsetup

// Other platforms already inherit the launcher's environment.
func PasswordDefaults(string) (map[string]string, error) { return nil, nil }

// The Linux launcher uses systemd's dedicated Web runtime directory.
func PublishBrowser(string, int) func() { return func() {} }
