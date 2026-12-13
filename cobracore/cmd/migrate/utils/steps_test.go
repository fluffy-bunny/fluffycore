package utils

import (
	"math"
	"strconv"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// `up --step 18446744073709551615` used to become Steps(-1), i.e. a DOWN migration.
func TestRun_RejectsOverflowingSteps(t *testing.T) {
	for _, md := range []MigrateDirection{MigrateUp, MigrateDown} {
		for _, steps := range []uint64{math.MaxUint64, math.MaxInt32 + 1, math.MaxInt64} {
			f := &fakeMigrator{}
			require.Error(t, run(f, md, steps, 0))
			require.Empty(t, f.calls, "no migration may run for steps=%d", steps)
		}
	}
	f := &fakeMigrator{}
	require.NoError(t, run(f, MigrateUp, math.MaxInt32, 0))
	require.Equal(t, []string{"steps:" + strconv.Itoa(math.MaxInt32)}, f.calls)
}

func TestUpPersistentPreRunE_RejectsOverflowingStep(t *testing.T) {
	oldStep := StepN
	defer func() {
		StepN = oldStep
		viper.Set("database", nil)
		viper.Set("source", nil)
		viper.Set("step", nil)
	}()
	StepN = 0
	viper.Set("database", "postgres://localhost/db")
	viper.Set("source", "file://somewhere")

	viper.Set("step", "18446744073709551615")
	require.Error(t, UpPersistentPreRunE(nil, nil))
	require.Equal(t, uint64(0), StepN)

	viper.Set("step", "3")
	require.NoError(t, UpPersistentPreRunE(nil, nil))
	require.Equal(t, uint64(3), StepN)
}
