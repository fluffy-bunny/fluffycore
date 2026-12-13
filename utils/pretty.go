package utils

import (
	"encoding/json"
	"fmt"
)

// PrettyJSON returns a pretty-printed JSON string for the given object.
//
// If obj cannot be marshaled (a channel, a func, a cyclic value, a failing MarshalJSON...)
// it returns a readable placeholder naming the type and the error instead of panicking.
// The value itself is not formatted with %v, so an unmarshalable struct carrying secrets
// is not leaked through the fallback.
func PrettyJSON(obj interface{}) string {
	jsonBytes, err := json.MarshalIndent(obj, "", "    ")
	if err != nil {
		return fmt.Sprintf("<PrettyJSON: cannot marshal %T: %v>", obj, err)
	}
	return string(jsonBytes)
}
