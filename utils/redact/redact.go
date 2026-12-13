package utils

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/fluffy-bunny/fluffycore/utils"
	"github.com/jinzhu/copier"
)

const RedactedString = "[[REDACTED]]"

// redactionFailed is printed by PrettyPrintRedacted when the redacted copy could not be made.
// It deliberately carries no data from the source.
const redactionFailed = "[[REDACTION FAILED]]"

// PrettyPrintRedacted prints a redacted copy of source (made into dest) as JSON.
// If the copy fails, dest may hold partially copied, unredacted data, so it is zeroed and
// only a fixed failure marker is printed.
func PrettyPrintRedacted(source, dest interface{}) {
	if err := MakeRedactedCopy(source, dest); err != nil {
		fmt.Println(redactionFailed)
		return
	}
	fmt.Println(utils.PrettyJSON(dest))
}

// clone returns a new zero value of oldObj's type; MakeRedactedCopy then deep-copies into
// it. It used to shallow-copy the fields first, so dest shared src's pointers and the deep
// copy wrote into (then Redact rewrote) the source's own nested structs.
func clone(oldObj interface{}) interface{} {
	return reflect.New(reflect.TypeOf(oldObj).Elem()).Interface()
}

// CloneAndRedact returns a redacted deep copy of source.
//
// A pointer source yields a pointer of the same type (as before). A non-pointer source
// (e.g. a struct value) yields a redacted value of the same type; it used to panic. A nil
// source, or a copy that fails, yields (nil, err): the partially copied value may hold
// unredacted data, so it is never returned.
func CloneAndRedact(source interface{}) (dest interface{}, err error) {
	if source == nil {
		return nil, errors.New("redact: CloneAndRedact: nil source")
	}
	srcType := reflect.TypeOf(source)
	if srcType.Kind() != reflect.Ptr {
		// Copy the value into an addressable pointer, redact that, and hand back the value.
		ptr := reflect.New(srcType)
		if err := MakeRedactedCopy(source, ptr.Interface()); err != nil {
			return nil, err
		}
		return ptr.Elem().Interface(), nil
	}
	dest = clone(source)
	if err := MakeRedactedCopy(source, dest); err != nil {
		return nil, err
	}
	return dest, nil
}

// MakeRedactedCopy deep-copies src into dst (a pointer) and redacts dst.
// On error dst is reset to its zero value, so a partial unredacted copy is not left behind.
func MakeRedactedCopy(src, dst interface{}) error {
	// DeepCopy: a shallow copy shares pointers and slices with src, so Redact walking into
	// them overwrote the ORIGINAL config's secrets -- e.g. after logging a redacted copy of
	// the config, a nested *OTELConfig's API key was "[[REDACTED]]" in the live config.
	err := copier.CopyWithOption(dst, src, copier.Option{DeepCopy: true})
	if err != nil {
		zeroPointee(dst)
		return err
	}
	Redact(reflect.ValueOf(dst))
	return nil
}

func zeroPointee(dst interface{}) {
	v := reflect.ValueOf(dst)
	if v.Kind() == reflect.Ptr && !v.IsNil() && v.Elem().CanSet() {
		v.Elem().Set(reflect.Zero(v.Elem().Type()))
	}
}

// Redact redacts, in place, every exported field tagged `redact:"..."` reachable from
// reflectValue. A tagged field may be a string, []byte, or any pointer, slice, array, map or
// interface around strings; every string in it is redacted. Untagged containers are walked
// to find tagged fields in the structs they hold. Unexported fields are skipped (they cannot
// be set). Containers reached through settable values (slices, maps, pointers, interfaces)
// are replaced by redacted copies rather than written through, so storage shared with
// another value -- e.g. the source of a shallow copy -- is not modified.
func Redact(reflectValue reflect.Value) {
	redactValue(reflectValue, false)
}

// redactValue walks v; tagged means v sits under a field carrying the redact tag.
func redactValue(v reflect.Value, tagged bool) {
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		if v.CanSet() {
			// Copy-on-write: point at a fresh copy of the pointee.
			cp := reflect.New(v.Type().Elem())
			cp.Elem().Set(v.Elem())
			v.Set(cp)
		}
		redactValue(v.Elem(), tagged) // recursion handles **T, ***T, ...

	case reflect.Interface:
		if v.IsNil() || !v.CanSet() {
			return
		}
		// The value inside an interface is not addressable: redact a copy and store it back.
		cp := reflect.New(v.Elem().Type()).Elem()
		cp.Set(v.Elem())
		redactValue(cp, tagged)
		v.Set(cp)

	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() {
				// reflect refuses to set values obtained through unexported fields.
				continue
			}
			// A tagged struct field is walked with its own fields' tags, as before.
			redactValue(v.Field(i), hasTag(sf, "redact"))
		}

	case reflect.Slice:
		if v.IsNil() {
			return
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			// []byte: redact as a string when tagged, nothing to find otherwise.
			if tagged && v.CanSet() {
				v.SetBytes([]byte(redactString(string(v.Bytes()))))
			}
			return
		}
		if v.CanSet() {
			cp := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			reflect.Copy(cp, v)
			v.Set(cp)
		}
		for i := 0; i < v.Len(); i++ {
			redactValue(v.Index(i), tagged)
		}

	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			redactValue(v.Index(i), tagged)
		}

	case reflect.Map:
		if v.IsNil() {
			return
		}
		// Map values are not addressable: redact copies and store them in a new map (or in
		// place when the map itself cannot be replaced).
		target := v
		if v.CanSet() {
			target = reflect.MakeMapWithSize(v.Type(), v.Len())
		}
		iter := v.MapRange()
		for iter.Next() {
			cp := reflect.New(v.Type().Elem()).Elem()
			cp.Set(iter.Value())
			redactValue(cp, tagged)
			target.SetMapIndex(iter.Key(), cp)
		}
		if v.CanSet() {
			v.Set(target)
		}

	case reflect.String:
		if tagged && v.CanSet() {
			v.SetString(redactString(v.String()))
		}
	}
}

func redactString(s string) string {
	if len(s) >= 8 {
		return s[:4] + RedactedString + s[len(s)-2:]
	} else if len(s) >= 6 {
		return s[:2] + RedactedString
	}
	return RedactedString
}
func hasTag(val reflect.StructField, tag string) bool {
	c := val.Tag
	g := c.Get(tag)
	return len(g) > 0
}

func indirect(v reflect.Value) reflect.Value {
	for v.Kind() == reflect.Ptr {
		return v.Elem()
	}
	return v
}
func indirectType(v reflect.Type) reflect.Type {
	for v.Kind() == reflect.Ptr || v.Kind() == reflect.Slice {
		return v.Elem()
	}
	return v
}
