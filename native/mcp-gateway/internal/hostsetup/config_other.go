//go:build !linux

package hostsetup

// Other platforms already inherit the launcher's environment.
func PasswordDefaults(string) (map[string]string, error) { return nil, nil }
