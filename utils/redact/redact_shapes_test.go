package utils

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type withUnexportedSecret struct {
	Name     string
	password string `redact:"true"`
}

func TestRedact_UnexportedTaggedFieldDoesNotPanic(t *testing.T) {
	src := &withUnexportedSecret{Name: "n", password: "supersecret"}
	require.NotPanics(t, func() {
		_, err := CloneAndRedact(src)
		require.NoError(t, err)
	})
	require.Equal(t, "supersecret", src.password)
}

type shapeInner struct {
	Secret string `redact:"true"`
	Plain  string
}

type shapes struct {
	Strings   []string          `redact:"true"`
	Bytes     []byte            `redact:"true"`
	StrMap    map[string]string `redact:"true"`
	StructMap map[string]shapeInner
	PtrMap    map[string]*shapeInner
	Iface     interface{}
	IfaceStr  interface{} `redact:"true"`
	PtrPtr    **shapeInner
	PtrPtrStr **string               `redact:"true"`
	Array     [2]string              `redact:"true"`
	Nested    map[string][]string    `redact:"true"`
	Any       map[string]interface{} `redact:"true"`
}

func newShapes() *shapes {
	inner := &shapeInner{Secret: "ptrptr-secret-1", Plain: "plain"}
	str := "ptrptr-string-2"
	strP := &str
	return &shapes{
		Strings:   []string{"slice-secret-1", "slice-secret-2"},
		Bytes:     []byte("bytes-secret-1"),
		StrMap:    map[string]string{"k": "map-secret-1"},
		StructMap: map[string]shapeInner{"k": {Secret: "structmap-secret", Plain: "plain"}},
		PtrMap:    map[string]*shapeInner{"k": {Secret: "ptrmap-secret-1", Plain: "plain"}},
		Iface:     &shapeInner{Secret: "iface-secret-1", Plain: "plain"},
		IfaceStr:  "iface-string-1",
		PtrPtr:    &inner,
		PtrPtrStr: &strP,
		Array:     [2]string{"array-secret-1", "array-secret-2"},
		Nested:    map[string][]string{"k": {"nested-secret-1"}},
		Any:       map[string]interface{}{"k": "any-secret-1", "s": shapeInner{Secret: "any-struct-1"}},
	}
}

func TestRedact_ContainerShapes(t *testing.T) {
	src := newShapes()
	out, err := CloneAndRedact(src)
	require.NoError(t, err)
	dst := out.(*shapes)

	// Same output format as a plain tagged string.
	require.Equal(t, []string{redactString("slice-secret-1"), redactString("slice-secret-2")}, dst.Strings)
	require.Equal(t, "slic[[REDACTED]]-1", dst.Strings[0])
	require.Equal(t, redactString("bytes-secret-1"), string(dst.Bytes))
	require.Equal(t, redactString("map-secret-1"), dst.StrMap["k"])
	require.Equal(t, redactString("structmap-secret"), dst.StructMap["k"].Secret)
	require.Equal(t, "plain", dst.StructMap["k"].Plain)
	require.Equal(t, redactString("ptrmap-secret-1"), dst.PtrMap["k"].Secret)
	require.Equal(t, redactString("iface-secret-1"), dst.Iface.(*shapeInner).Secret)
	require.Equal(t, "plain", dst.Iface.(*shapeInner).Plain)
	require.Equal(t, redactString("iface-string-1"), dst.IfaceStr)
	require.Equal(t, redactString("ptrptr-secret-1"), (**dst.PtrPtr).Secret)
	require.Equal(t, redactString("ptrptr-string-2"), **dst.PtrPtrStr)
	require.Equal(t, [2]string{redactString("array-secret-1"), redactString("array-secret-2")}, dst.Array)
	require.Equal(t, redactString("nested-secret-1"), dst.Nested["k"][0])
	require.Equal(t, redactString("any-secret-1"), dst.Any["k"])
	require.Equal(t, redactString("any-struct-1"), dst.Any["s"].(shapeInner).Secret)

	// The source is untouched, whatever copier shared with dst.
	fresh := newShapes()
	require.Equal(t, fresh.Strings, src.Strings)
	require.Equal(t, fresh.Bytes, src.Bytes)
	require.Equal(t, fresh.StrMap, src.StrMap)
	require.Equal(t, fresh.StructMap, src.StructMap)
	require.Equal(t, "ptrmap-secret-1", src.PtrMap["k"].Secret)
	require.Equal(t, "iface-secret-1", src.Iface.(*shapeInner).Secret)
	require.Equal(t, "iface-string-1", src.IfaceStr)
	require.Equal(t, "ptrptr-secret-1", (**src.PtrPtr).Secret)
	require.Equal(t, "ptrptr-string-2", **src.PtrPtrStr)
	require.Equal(t, fresh.Array, src.Array)
	require.Equal(t, fresh.Nested, src.Nested)
	require.Equal(t, "any-secret-1", src.Any["k"])
	require.Equal(t, "any-struct-1", src.Any["s"].(shapeInner).Secret)
}

func TestRedact_PlainStringFormatUnchanged(t *testing.T) {
	require.Equal(t, "1234[[REDACTED]]90", redactString("1234567890"))
	require.Equal(t, "12[[REDACTED]]", redactString("123456"))
	require.Equal(t, "[[REDACTED]]", redactString("123"))
}

func TestCloneAndRedact_NonPointer(t *testing.T) {
	src := shapeInner{Secret: "value-secret-1", Plain: "plain"}
	var out interface{}
	require.NotPanics(t, func() {
		var err error
		out, err = CloneAndRedact(src)
		require.NoError(t, err)
	})
	dst, ok := out.(shapeInner)
	require.True(t, ok, "non-pointer source returns a value of the same type, got %T", out)
	require.Equal(t, redactString("value-secret-1"), dst.Secret)
	require.Equal(t, "plain", dst.Plain)
	require.Equal(t, "value-secret-1", src.Secret)
}

func TestCloneAndRedact_Nil(t *testing.T) {
	require.NotPanics(t, func() {
		out, err := CloneAndRedact(nil)
		require.Error(t, err)
		require.Nil(t, out)
	})
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	require.NoError(t, w.Close())
	var buf bytes.Buffer
	_, err = io.Copy(&buf, r)
	require.NoError(t, err)
	return buf.String()
}

func TestPrettyPrintRedacted_CopyErrorPrintsNothingSensitive(t *testing.T) {
	src := &shapeInner{Secret: "never-print-this-secret", Plain: "plain"}
	// copier refuses to copy a struct into a non-pointer destination.
	var dst shapeInner
	out := captureStdout(t, func() { PrettyPrintRedacted(src, dst) })
	require.False(t, strings.Contains(out, "never-print-this-secret"), out)
	require.Contains(t, out, redactionFailed)
}
