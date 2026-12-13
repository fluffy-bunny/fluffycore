package reflect

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHasReturnType_NilDoesNotPanic(t *testing.T) {
	require.NotPanics(t, func() {
		require.False(t, HasReturnType[error](nil))
	})
}
