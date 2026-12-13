package mongostore

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func mustRaw(t *testing.T, d bson.D) bson.Raw {
	t.Helper()
	b, err := bson.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A delete event whose _id is not a string (e.g. an ObjectID) used to panic in
// StringValue, killing the process from the Run goroutine.
func TestDecodeEvent_NonStringIDIsAnError(t *testing.T) {
	raw := mustRaw(t, bson.D{
		{Key: "operationType", Value: "delete"},
		{Key: "documentKey", Value: bson.D{{Key: "_id", Value: bson.NewObjectID()}}},
	})
	change, err := decodeEvent(raw)
	if err == nil || change != nil {
		t.Fatalf("expected an error, got change=%v err=%v", change, err)
	}

	// documentKey missing entirely
	if _, err := decodeEvent(mustRaw(t, bson.D{{Key: "operationType", Value: "delete"}})); err == nil {
		t.Fatal("expected an error for a delete event without documentKey")
	}

	// operationType of the wrong type
	if _, err := decodeEvent(mustRaw(t, bson.D{{Key: "operationType", Value: int32(1)}})); err == nil {
		t.Fatal("expected an error for a non-string operationType")
	}

	// a string _id still works
	change, err = decodeEvent(mustRaw(t, bson.D{
		{Key: "operationType", Value: "delete"},
		{Key: "documentKey", Value: bson.D{{Key: "_id", Value: "f1"}}},
	}))
	if err != nil || change == nil || change.Op != ChangeOpDelete || change.Name != "f1" {
		t.Fatalf("got change=%+v err=%v", change, err)
	}
}

// Decode errors used to be dropped with `_ = fmt.Errorf(...)`.
func TestReportDecodeError_UsesCallback(t *testing.T) {
	var got error
	c := &FilterCDC{OnDecodeError: func(err error) { got = err }}
	_, err := decodeEvent(mustRaw(t, bson.D{{Key: "operationType", Value: int32(1)}}))
	c.reportDecodeError(t.Context(), err)
	if got == nil || got != err {
		t.Fatalf("callback got %v, want %v", got, err)
	}
	// nil callback: logs, must not panic
	(&FilterCDC{}).reportDecodeError(t.Context(), err)
}
