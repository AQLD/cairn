package engine

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckMCP(t *testing.T) {
	s := &MCPServer{Name: "tickets", Tools: []string{"search_tickets"}}
	cases := []struct {
		name, body   string
		refused      bool
		calls, lists int
		answer       string // a substring of the refusal
	}{
		{"an allowed call", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_tickets","arguments":{"q":"x"}}}`, false, 1, 0, ""},
		{"a tool off the list", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"delete_project"}}`, true, 1, 0, "tool delete_project is not allowed"},
		{"tools/list", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, false, 0, 1, ""},
		{"initialize and a notification", `[{"jsonrpc":"2.0","id":4,"method":"initialize","params":{}},{"jsonrpc":"2.0","method":"notifications/initialized"}]`, false, 0, 0, ""},
		{"an unknown method", `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"file:///etc/passwd"}}`, true, 0, 0, "method resources/read is not allowed"},
		{"a batch with one refused call", `[{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"search_tickets"}},{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"delete_project"}}]`, true, 2, 0, "another request in this batch was refused"},
	}
	for _, c := range cases {
		calls, lists, refusal, err := checkMCP(s, []byte(c.body))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (refusal != nil) != c.refused || len(calls) != c.calls || (lists && c.lists == 0) || (!lists && c.lists == 1) {
			t.Fatalf("%s: refusal %q, %d calls, lists %v", c.name, refusal, len(calls), lists)
		}
		if c.answer != "" && !strings.Contains(string(refusal), c.answer) {
			t.Fatalf("%s: refusal %s, want it to say %q", c.name, refusal, c.answer)
		}
	}
	// argument names are kept for the audit, never values
	calls, _, _, _ := checkMCP(s, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_tickets","arguments":{"query":"secret plans","limit":5}}}`))
	if strings.Join(calls[0].args, ",") != "limit,query" {
		t.Fatalf("argument names %v", calls[0].args)
	}
	if _, _, _, err := checkMCP(s, []byte(`not json`)); err == nil {
		t.Fatal("a body that is not JSON-RPC was let through")
	}
}

func TestFilterToolList(t *testing.T) {
	s := &MCPServer{Name: "tickets", Tools: []string{"search_tickets"}}
	list := `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search_tickets"},{"name":"delete_project"}]}}`
	names := func(body []byte) string {
		var m struct {
			Result struct {
				Tools []struct{ Name string } `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		var out []string
		for _, tl := range m.Result.Tools {
			out = append(out, tl.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names(filterToolList(s, "application/json", []byte(list))); got != "search_tickets" {
		t.Fatalf("plain JSON: tools %s", got)
	}
	sse := "event: message\ndata: " + list + "\n\n"
	out := string(filterToolList(s, "text/event-stream", []byte(sse)))
	if strings.Contains(out, "delete_project") || !strings.Contains(out, "event: message\n") {
		t.Fatalf("event stream: %q", out)
	}
	data := strings.TrimSpace(strings.TrimPrefix(strings.Split(out, "\n")[1], "data:"))
	if got := names([]byte(data)); got != "search_tickets" {
		t.Fatalf("event stream: tools %s", got)
	}
}
