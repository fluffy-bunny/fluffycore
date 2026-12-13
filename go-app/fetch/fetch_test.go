package fetch

import "testing"

// Each call used to write into the package-level DefaultRequestInit, so one call's
// callerID, headers and body leaked into the next.
func TestBuildRequestInit_DoesNotShareState(t *testing.T) {
	a, err := buildRequestInit(&CallInput{Method: "POST", Url: "/a", CallerID: "caller-a",
		CustomHeaders: map[string]string{"X-Csrf-Token": "t"}, Data: map[string]int{"x": 1}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := buildRequestInit(&CallInput{Url: "/b"})
	if err != nil {
		t.Fatal(err)
	}

	if _, leaked := b["callerID"]; leaked {
		t.Fatal("callerID leaked into a later call")
	}
	if b["method"] != "GET" || b["body"] != nil {
		t.Fatalf("method/body leaked: %v %v", b["method"], b["body"])
	}
	if _, leaked := b["headers"].(map[string]interface{})["X-Csrf-Token"]; leaked {
		t.Fatal("custom header leaked into a later call")
	}
	if a["body"] != `{"x":1}` || a["callerID"] != "caller-a" {
		t.Fatalf("first call's own fields wrong: %v", a)
	}
	for _, k := range []string{"url", "body", "callerID"} {
		if DefaultRequestInit[k] != nil && DefaultRequestInit[k] != "" {
			t.Fatalf("DefaultRequestInit[%q] was modified: %v", k, DefaultRequestInit[k])
		}
	}
}

// Decoding used to target a **Response: a JSON null body nil'ed the local pointer and the
// status assignment panicked.
func TestDecodeResponse_NullBody(t *testing.T) {
	type user struct{ Name string }
	u := &user{}
	out := &Response{Data: u}
	if err := decodeResponse("null", 204, out); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Code != 204 {
		t.Fatalf("code = %d", out.Code)
	}
}

// Decoding fills the caller's object, including the inner Data pointer.
func TestDecodeResponse_DecodesIntoExistingObject(t *testing.T) {
	type user struct{ Name string }
	u := &user{}
	out := &Response{Data: u}
	if err := decodeResponse(`{"message":"ok","data":{"Name":"alice"}}`, 200, out); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Message != "ok" || u.Name != "alice" || out.Code != 200 {
		t.Fatalf("decoded wrong: %+v %+v", out, u)
	}
}

// A decode error used to be logged only; output.Error stayed nil.
func TestDecodeResponse_ErrorIsSetOnOutput(t *testing.T) {
	out := &Response{}
	err := decodeResponse(`{not json`, 200, out)
	if err == nil || out.Error == nil {
		t.Fatalf("expected error on output, got err=%v output.Error=%v", err, out.Error)
	}
}
