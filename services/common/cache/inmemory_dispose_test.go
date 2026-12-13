package cache

import (
	"testing"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_contracts_common "github.com/fluffy-bunny/fluffycore/contracts/common"
	ttlcache "github.com/jellydator/ttlcache/v2"
	require "github.com/stretchr/testify/require"
)

// The singleton cache had Close but no Dispose, so the DI container never closed it and
// ttlcache's expiry goroutine leaked.
func TestMemoryCache_ContainerDisposeClosesCache(t *testing.T) {
	b := di.Builder()
	AddMemoryCache(b)
	container := b.Build()

	c := di.Get[fluffycore_contracts_common.ISingletonMemoryCache](container)
	require.NoError(t, c.Set("k", "v"))

	container.(di.Disposable).Dispose()

	_, err := c.Get("k")
	require.ErrorIs(t, err, ttlcache.ErrClosed)

	// idempotent, also after an explicit Close
	svc := c.(*service)
	require.NotPanics(t, svc.Dispose)
	require.ErrorIs(t, svc.Close(), ttlcache.ErrClosed)
	require.NotPanics(t, svc.Dispose)
}
