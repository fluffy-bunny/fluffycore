package gencert

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestValidForFromDays(t *testing.T) {
	d, err := validForFromDays(0)
	require.NoError(t, err)
	require.Equal(t, time.Duration(0), d, "0 still means the 90-day default (applied by certgen.NewBundle)")

	d, err = validForFromDays(365)
	require.NoError(t, err)
	require.Equal(t, 365*24*time.Hour, d)

	d, err = validForFromDays(maxValidDays)
	require.NoError(t, err)
	require.Greater(t, d, time.Duration(0))

	for _, bad := range []int{-1, -365, maxValidDays + 1, 106752, 1 << 40} {
		_, err := validForFromDays(bad)
		require.Error(t, err, bad)
	}
}

func TestRun_RejectsBadDays(t *testing.T) {
	oldOut, oldDays, oldForever, oldForce := outDir, validDays, forever, force
	defer func() { outDir, validDays, forever, force = oldOut, oldDays, oldForever, oldForce }()
	outDir = t.TempDir()
	forever = false
	force = true
	for _, bad := range []int{-1, 106752} {
		validDays = bad
		require.Error(t, run(), bad)
	}
}
