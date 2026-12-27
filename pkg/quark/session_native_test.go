package quark

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSessionPersistsNativeAuthWithPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "session.json")
	store := NewCookieStore("__kuus=session-kuus; __uus=session-uus; ctoken=session-ctoken")
	auth := &NativeAuth{
		KPS:   "header-kps-material",
		Sign:  "header-sign-material",
		VCode: "header-vcode-material",
	}
	if err := SaveSessionWithNativeAuth(path, store, "native-user", auth); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows does not expose POSIX mode bits through os.Stat: files read back
	// as 0666 and Chmod only toggles the read-only attribute. The 0600 mode is
	// enforced and asserted on Unix; Windows relies on the per-user profile
	// directory ACL inherited by the temporary file.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("session mode = %o, want 600", info.Mode().Perm())
	}
	loaded, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NativeAuth == nil || !loaded.NativeAuth.Complete() {
		t.Fatal("native headers were not restored")
	}
	if loaded.NativeAuth.KPS != auth.KPS || loaded.NativeAuth.Sign != auth.Sign || loaded.NativeAuth.VCode != auth.VCode {
		t.Fatal("native header material changed during persistence")
	}
	if loaded.Cookie != store.Header() || loaded.Nickname != "native-user" {
		t.Fatal("session cookies or nickname changed during persistence")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"native_auth"`) || !strings.Contains(string(raw), `"kps_wg"`) {
		t.Fatal("native auth is not represented explicitly in the session format")
	}
}

func TestInvalidNativeAuthIsNotPersistedOrSent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	store := NewCookieStore("__kuus=session-kuus; __uus=session-uus")
	for _, invalid := range []*NativeAuth{
		nil,
		{KPS: "k", Sign: "s"},
		{KPS: "k", Sign: "s", VCode: "v\r\nX-Injected: yes"},
		{KPS: "k", Sign: "s\r\nX-Injected: yes", VCode: "v"},
	} {
		if err := SaveSessionWithNativeAuth(path, store, "", invalid); err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadSession(path)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.NativeAuth != nil {
			t.Fatal("incomplete or unsafe native auth was persisted")
		}
		client := NewClient(NewCookieStore(loaded.Cookie), Options{NativeAuth: invalid})
		if client.NativeAuth() != nil {
			t.Fatal("incomplete or unsafe native auth was attached to a client")
		}
	}
}
