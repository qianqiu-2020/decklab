//go:build decklab_registry_slice

package stationvisual

import (
	"testing"

	"golang.org/x/sys/windows"
)

func setVideoFileACL(t *testing.T, path, extra string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)(A;;FA;;;BA)" + extra)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func allowVideoReaders(t *testing.T, name string) {
	t.Helper()
	setVideoFileACL(t, name, "(A;;FR;;;BU)")
}

func checkUntrustedVideoFile(t *testing.T, name string, s *Service) {
	t.Helper()
	// Go reports the same file mode for these grants and the approved ACL.
	for _, permission := range []string{"FW", "WD", "WO", "SD", "0x00000004"} {
		// Use an unassigned test principal, never give real users write access.
		setVideoFileACL(t, name, "(A;;"+permission+";;;S-1-5-21-12345-67890-99999-43210)")
		if s.videoURL() != "" {
			t.Errorf("accepted another writer with rights %s", permission)
		}
	}
}
