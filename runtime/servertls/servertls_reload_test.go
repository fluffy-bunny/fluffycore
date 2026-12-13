package servertls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"testing"
	"time"

	fluffycore_contracts_config "github.com/fluffy-bunny/fluffycore/contracts/config"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
)

// A failed check used to leave lastChecked alone, so while a file was missing every
// handshake re-stat'ed the files and logged an error. Failures must now be retried at the
// normal interval, and the last good certificate must keep being served.
func TestReloadingCertificate_FailedCheckIsThrottled(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, _, _ := genServerCertFiles(t, dir)

	interval := 200 * time.Millisecond
	reloading, err := newReloadingCertificate(certFile, keyFile, "", interval)
	require.NoError(t, err)
	good, err := reloading.GetCertificate(nil)
	require.NoError(t, err)

	require.NoError(t, os.Remove(keyFile))
	time.Sleep(interval + 50*time.Millisecond)

	require.Error(t, reloading.reload(false), "the due check must see the missing key")
	require.NoError(t, reloading.reload(false), "an immediate retry must be throttled, not re-check")

	served, err := reloading.GetCertificate(nil)
	require.NoError(t, err)
	require.Same(t, good, served, "the last good certificate must keep being served")
}

// IsMutualTLSEnabled used to return true for any client CA path, whatever the mode and
// even with TLS off.
func TestIsMutualTLSEnabled_RequiresTLSAndVerifyingMode(t *testing.T) {
	base := func(mode string) *fluffycore_contracts_config.CoreConfig {
		return &fluffycore_contracts_config.CoreConfig{TLSEnabled: true, TLSClientCAFile: "ca.pem", TLSClientAuth: mode}
	}
	require.False(t, IsMutualTLSEnabled(&fluffycore_contracts_config.CoreConfig{TLSClientCAFile: "ca.pem"}), "TLS off")
	require.False(t, IsMutualTLSEnabled(base(ClientAuthNone)), "none never verifies client certs")
	require.False(t, IsMutualTLSEnabled(base(ClientAuthRequest)), "request never verifies client certs")
	require.False(t, IsMutualTLSEnabled(base("bogus")), "invalid mode")
	require.True(t, IsMutualTLSEnabled(base("")))
	require.True(t, IsMutualTLSEnabled(base(ClientAuthVerifyIfGiven)))
	require.True(t, IsMutualTLSEnabled(base(ClientAuthRequire)))
	require.True(t, IsMutualTLSEnabled(&fluffycore_contracts_config.CoreConfig{TLSCertsDir: "/certs", TLSClientAuth: ClientAuthRequire}))
	require.False(t, IsMutualTLSEnabled(&fluffycore_contracts_config.CoreConfig{TLSCertsDir: "/certs", TLSClientAuth: ClientAuthNone}))
}

func selfSignedPEM(t *testing.T, notBefore, notAfter time.Time) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func TestCertValidityProblem(t *testing.T) {
	now := time.Now()
	require.Empty(t, certValidityProblem(&x509.Certificate{NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}, now))
	require.Contains(t, certValidityProblem(&x509.Certificate{NotBefore: now.Add(-2 * time.Hour), NotAfter: now.Add(-time.Hour)}, now), "expired")
	require.Contains(t, certValidityProblem(&x509.Certificate{NotBefore: now.Add(time.Hour), NotAfter: now.Add(2 * time.Hour)}, now), "not valid until")
	require.Empty(t, certValidityProblem(nil, now))
}

// Reload never looked at validity. An expired certificate must still load (warn, don't
// reject) and a warning must be logged.
func TestReloadingCertificate_ExpiredCertWarnsButLoads(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	dir := t.TempDir()
	certPEM, keyPEM := selfSignedPEM(t, time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour))
	certFile := writeFile(t, dir, "server-cert.pem", certPEM)
	keyFile := writeFile(t, dir, "server-key.pem", keyPEM)

	reloading, err := newReloadingCertificate(certFile, keyFile, "", time.Hour)
	require.NoError(t, err, "an expired certificate must not fail startup")
	cert, err := reloading.GetCertificate(nil)
	require.NoError(t, err)
	require.NotNil(t, cert)
	require.Contains(t, buf.String(), `"level":"warn"`)
	require.Contains(t, buf.String(), "certificate expired")
}
