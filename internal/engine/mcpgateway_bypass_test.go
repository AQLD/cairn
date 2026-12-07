package engine

import (
	"testing"
)

// A call must be checked as the server will read it: the server may match
// keys exactly, so a differently cased copy must not hide a tool call.
func TestCheckMCPRefusesLookalikeKeys(t *testing.T) {
	s := &MCPServer{Name: "mail", Tools: []string{"read"}}
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","Method":"ping","params":{"name":"send"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send","Name":"read"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send"},"Params":{"name":"read"}}`,
	} {
		_, _, refusal, err := checkMCP(s, []byte(body))
		if refusal == nil && err == nil {
			t.Errorf("forwarded: %s", body)
		}
	}
}

// What reaches the server is what was checked, including a repeated key and a large id.
func TestMCPForwardsOnlyWhatItChecked(t *testing.T) {
	got, err := canonicalRPC([]byte(`{"method":"tools/call","method":"ping","id":12345678901234567890}`))
	if err != nil || string(got) != `{"id":12345678901234567890,"method":"ping"}` {
		t.Fatal(string(got), err)
	}
}
