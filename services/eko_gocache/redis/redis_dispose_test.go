package redis

import (
	"context"
	"testing"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_contracts_eko_gocache "github.com/fluffy-bunny/fluffycore/contracts/eko_gocache"
	go_redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// The go-redis client used to be created and never closed, so its pool outlived the
// container. Disposing the container must close it (no redis server is needed: go-redis
// does not dial until the first command, and a closed client fails without dialing).
func TestRedisCache_ContainerDisposeClosesClient(t *testing.T) {
	b := di.Builder()
	di.AddInstance[*fluffycore_contracts_eko_gocache.RedisCacheOptions](b, &fluffycore_contracts_eko_gocache.RedisCacheOptions{
		Addr: "127.0.0.1:1", // never dialed
	})
	AddIRedisCache(b)
	container := b.Build()

	svc := di.Get[*service](container)
	require.NotNil(t, svc.client)

	container.(di.Disposable).Dispose()

	err := svc.client.Ping(context.Background()).Err()
	require.ErrorIs(t, err, go_redis.ErrClosed)

	// idempotent
	require.NotPanics(t, svc.Dispose)
}
