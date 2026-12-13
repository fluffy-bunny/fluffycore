package utils

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIsZero_NilPointerToZeroerValueReceiver(t *testing.T) {
	require.NotPanics(t, func() {
		require.True(t, IsZero(reflect.ValueOf(struct{ At *time.Time }{})))
	})
	now := time.Now()
	require.False(t, IsZero(reflect.ValueOf(struct{ At *time.Time }{At: &now})))
	var nilTime *time.Time
	require.True(t, IsZero(reflect.ValueOf(nilTime)))
	require.True(t, IsEmptyOrNil(nilTime))

	// An interface holding a typed nil pointer keeps its previous answer (not zero) but no
	// longer panics.
	require.NotPanics(t, func() {
		require.False(t, IsZero(reflect.ValueOf(struct{ V interface{} }{V: nilTime})))
	})
}

func TestPrettyJSON_UnmarshalableDoesNotPanic(t *testing.T) {
	var out string
	require.NotPanics(t, func() { out = PrettyJSON(make(chan int)) })
	require.True(t, strings.HasPrefix(out, "<PrettyJSON: cannot marshal chan int"), out)
	require.Equal(t, "{\n    \"a\": 1\n}", PrettyJSON(map[string]int{"a": 1}))
}

func TestDuration_UnmarshalJSON_Null(t *testing.T) {
	d := Duration(5 * time.Second)
	require.NoError(t, json.Unmarshal([]byte("null"), &d))
	require.Equal(t, Duration(0), d)

	var cfg struct {
		TTL Duration `json:"ttl"`
	}
	require.NoError(t, json.Unmarshal([]byte(`{"ttl": null}`), &cfg))
	require.Equal(t, Duration(0), cfg.TTL)

	// An empty string is still rejected.
	require.Error(t, json.Unmarshal([]byte(`""`), &d))
}
