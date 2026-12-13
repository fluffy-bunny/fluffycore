package tasks

import (
	"testing"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_contracts_tasks "github.com/fluffy-bunny/fluffycore/contracts/tasks"
	"github.com/stretchr/testify/require"
)

// The singleton scheduler used to keep running after its container was disposed.
func TestScheduler_ContainerDisposeStopsScheduler(t *testing.T) {
	b := di.Builder()
	AddTasksServices(b)
	container := b.Build()

	sch := di.Get[fluffycore_contracts_tasks.ISingletonScheduler](container)
	require.NoError(t, sch.Start())
	_, err := sch.Add(task())
	require.NoError(t, err)

	container.(di.Disposable).Dispose()

	_, err = sch.Add(task())
	require.ErrorIs(t, err, ErrNotStarted, "dispose must stop the scheduler")

	// idempotent
	require.NotPanics(t, sch.(*service).Dispose)
}
