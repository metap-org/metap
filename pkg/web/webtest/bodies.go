package webtest

// Input is the body of an action call: Input("hours", 3) is {"input":{"hours":3}}.
func Input(pairs ...any) map[string]any {
	input := map[string]any{}
	for i := 0; i+1 < len(pairs); i += 2 {
		input[pairs[i].(string)] = pairs[i+1]
	}
	return map[string]any{"input": input}
}

// Write is the body of a record write: the version the caller read, and the fields it changes.
func Write(version int, fields map[string]any) map[string]any {
	return map[string]any{"version": version, "data": fields}
}

// Want fails the test, showing the answer, unless the status is the expected one.
func (r Response) Want(status int) Response {
	r.t.Helper()
	if r.Status != status {
		r.t.Errorf("status = %d, want %d: %s", r.Status, status, r.Body)
	}
	return r
}
