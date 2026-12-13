package pkcs8enc

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecrypt_NilBlockReturnsError(t *testing.T) {
	require.NotPanics(t, func() {
		der, err := Decrypt(nil, "password")
		require.Error(t, err)
		require.Nil(t, der)
	})
}
