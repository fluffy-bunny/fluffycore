package certgen

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNewBundle_NegativeValidForRejected(t *testing.T) {
	_, err := NewBundle(BundleOptions{ServerCommonName: "localhost", ClientCommonName: "c", ValidFor: -time.Hour})
	require.Error(t, err)

	// 0 still means the 90-day default.
	b, err := NewBundle(BundleOptions{ServerCommonName: "localhost", ClientCommonName: "c"})
	require.NoError(t, err)
	got := b.Server.Cert.NotAfter.Sub(b.Server.Cert.NotBefore)
	require.InDelta(t, float64(90*24*time.Hour), float64(got), float64(48*time.Hour))
}

// os.WriteFile ignores its mode for an existing file, so force=true left a pre-existing
// 0644 ca-key.pem world-readable.
func TestBundle_WriteFiles_ForceTightensExistingKeyMode(t *testing.T) {
	dir := t.TempDir()
	for _, f := range bundleFileNames {
		require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte("old"), 0o644))
		require.NoError(t, os.Chmod(filepath.Join(dir, f), 0o644)) // defeat umask
	}
	b, err := NewBundle(BundleOptions{ServerCommonName: "localhost", ClientCommonName: "c"})
	require.NoError(t, err)
	require.NoError(t, b.WriteFiles(dir, true))

	for _, f := range bundleFileNames {
		data, err := os.ReadFile(filepath.Join(dir, f))
		require.NoError(t, err)
		require.NotEqual(t, "old", string(data), f)
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not meaningful on Windows; contents verified above")
	}
	for _, f := range []string{"ca-key.pem", "server-key.pem", "client-key.pem"} {
		info, err := os.Stat(filepath.Join(dir, f))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), f)
	}
}
