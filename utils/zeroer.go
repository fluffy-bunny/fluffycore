package utils

import "reflect"

// Zeroer :
type Zeroer interface {
	IsZero() bool
}

/*
IsZero : determine is zero value
1. string => empty string
2. bool => false
3. function => nil
4. map => nil (uninitialized map)
5. slice => nil (uninitialized slice)
*/
func IsZero(v reflect.Value) bool {
	if !v.IsValid() {
		return true
	}

	if !v.CanInterface() {
		// Unexported struct field: v.Interface() would panic.
		return v.IsZero()
	}
	// A nil pointer is zero (it already was, via the final comparison). This must come before
	// the Zeroer assertion: a nil *T whose T has a value-receiver IsZero (e.g. *time.Time)
	// satisfies Zeroer, and calling it panics.
	if v.Kind() == reflect.Ptr && v.IsNil() {
		return true
	}
	it := v.Interface()
	// An interface holding a typed nil pointer: skip the Zeroer call for the same reason and
	// keep the previous answer (a non-nil interface is not zero).
	if !holdsNilPointer(v) {
		if x, ok := it.(Zeroer); ok {
			return x.IsZero()
		}
	}

	switch v.Kind() {
	case reflect.Interface, reflect.Func:
		return v.IsNil()
	case reflect.Slice, reflect.Map:
		return v.IsNil() || v.Len() == 0
	case reflect.Array:
		if v.Len() == 0 {
			return true
		}
		z := true
		for i := 0; i < v.Len(); i++ {
			z = z && IsZero(v.Index(i))
		}
		return z
	case reflect.Struct:
		z := true
		for i := 0; i < v.NumField(); i++ {
			z = z && IsZero(v.Field(i))
		}
		return z
	}

	// Compare other types directly:
	z := reflect.Zero(v.Type())
	return it == z.Interface()
}

// holdsNilPointer reports whether v is a non-nil interface value holding a nil pointer.
func holdsNilPointer(v reflect.Value) bool {
	if v.Kind() != reflect.Interface || v.IsNil() {
		return false
	}
	e := v.Elem()
	return e.Kind() == reflect.Ptr && e.IsNil()
}

// IsEmptyOrNil checks if a value is empty or nil, useful for strings and arrays
func _isEmptyOrNil(i interface{}) bool {
	if _isNil(i) {
		return true
	}

	switch reflect.TypeOf(i).Kind() {
	case reflect.Ptr, reflect.Map, reflect.Array, reflect.Chan, reflect.Slice:
		// Not nil (checked above); an array is empty when all its elements are zero.
		return IsZero(reflect.ValueOf(i))
	case reflect.String:
		return i == ""
	}
	return false //everything else here is a primitive
}

// define an alias for IsEmptyOrNil
var IsNilOrEmpty = _isEmptyOrNil
var IsEmptyOrNil = _isEmptyOrNil

// InNotEmptyOrNil checks if a value is not empty or nil, useful for strings and arrays
func _isNotEmptyOrNil(i interface{}) bool {
	return !IsEmptyOrNil(i)
}

var IsNotEmptyOrNil = _isNotEmptyOrNil
var IsNotNilOrEmpty = _isNotEmptyOrNil

// IsNil is a wholistic nil checker
func _isNil(i interface{}) bool {
	if i == nil {
		return true
	}
	switch reflect.TypeOf(i).Kind() {
	// Only kinds that can be nil. reflect.Array used to be listed here, and IsNil panics on
	// arrays -- IsNil([2]int{}) crashed.
	case reflect.Ptr, reflect.Map, reflect.Chan, reflect.Slice, reflect.Func, reflect.UnsafePointer:
		return reflect.ValueOf(i).IsNil()
	}
	return false //everything else here is a primitive
}

// IsNotNil is a wholistic nil checker
func _isNotNil(i interface{}) bool {
	return !IsNil(i)
}

var IsNil = _isNil
var IsNotNil = _isNotNil
