package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/AQLD/cairn/internal/runtime"
)

func TestHostCovered(t *testing.T) {
	policy := []string{"pypi.org", "*.corp.example", "10.20.0.0/16", "192.0.2.7"}
	for entry, want := range map[string]bool{
		"pypi.org":           true,
		"PyPI.org.":          true,
		"files.pypi.org":     false, // a name does not cover its subdomains
		"git.corp.example":   true,
		"*.git.corp.example": true,
		"*.corp.example":     true,
		"corp.example":       false,
		"evilcorp.example":   false,
		"10.20.3.4":          true,
		"10.20.3.0/24":       true,
		"10.0.0.0/8":         false, // wider than the policy's range
		"10.21.0.1":          false,
		"192.0.2.7":          true,
		"192.0.2.8":          false,
	} {
		if got := hostCovered(policy, entry); got != want {
			t.Errorf("hostCovered(%q) = %v, want %v", entry, got, want)
		}
	}
}

func TestPolicyRefuses(t *testing.T) {
	p := &Policy{Hosts: []string{"pypi.org"}, MCP: []MCPGrant{{URL: "https://t.example/mcp", Tools: []string{"search"}}}, Credentials: []string{"TOK"}}
	r := rule{policy: p}
	for name, c := range map[string]struct {
		a    asked
		want bool
	}{
		"nothing":                  {asked{}, false},
		"allowed host":             {asked{Network: true, Egress: []string{"pypi.org"}}, false},
		"open network":             {asked{Network: true}, true},
		"secrets open the network": {asked{Secrets: []string{"TOK"}}, true},
		"MCP alone limits it":      {asked{Network: true, MCP: []MCPServer{{Name: "t", URL: "https://t.example/mcp", Tools: []string{"search"}, Secret: "TOK"}}}, false},
		"MCP secret not granted":   {asked{MCP: []MCPServer{{Name: "t", URL: "https://t.example/mcp", Tools: []string{"search"}, Secret: "X"}}}, true},
		"star tool":                {asked{MCP: []MCPServer{{Name: "t", URL: "https://t.example/mcp", Tools: []string{"*"}}}}, true},
		"other url":                {asked{MCP: []MCPServer{{Name: "t", URL: "https://t.example/mcp2", Tools: []string{"search"}}}}, true},
		"docker":                   {asked{Docker: true}, true},
	} {
		if got := r.refuses(c.a) != ""; got != c.want {
			t.Errorf("%s: refused %v (%q), want %v", name, got, r.refuses(c.a), c.want)
		}
	}
	any := rule{policy: &Policy{Hosts: []string{"*"}, MCP: []MCPGrant{{URL: "*", Tools: []string{"*"}}}, Credentials: []string{"*"}, Docker: true}}
	if w := any.refuses(asked{Network: true, Docker: true, Secrets: []string{"A"}, MCP: []MCPServer{{Name: "t", URL: "https://x/mcp", Tools: []string{"*"}}}}); w != "" {
		t.Errorf("an allow-everything policy refused %s", w)
	}
	if w := (rule{legacy: true}).refuses(asked{Docker: true}); w != "" {
		t.Errorf("the pre-policy rule refused %s", w)
	}
}

func TestPolicyLimits(t *testing.T) {
	key := rule{policy: &Policy{Hosts: []string{"*"}, Limits: &PolicyLimits{CPUs: 4, MemoryMB: 2048, RunHours: 10}}}
	user := rule{policy: &Policy{Hosts: []string{"*"}, Limits: &PolicyLimits{CPUs: 2, DiskMB: 4096}}}
	req := CreateRequest{Limits: runtime.Limits{MemoryMB: 1024}}
	fillLimits([]rule{key, user}, &req)
	if req.Limits.CPUs != 2 || req.Limits.MemoryMB != 1024 || req.Limits.DiskMB != 4096 || req.Quota == nil || req.Quota.RunSeconds != 36000 {
		t.Fatalf("filled %+v quota %+v: want the smallest of both, and what was asked", req.Limits, req.Quota)
	}
	a := asked{Limits: req.Limits, Quota: req.Quota}
	if w := key.refuses(a) + user.refuses(a); w != "" {
		t.Fatalf("a filled request refused: %s", w)
	}
	a.Limits.CPUs = 3
	if user.refuses(a) == "" {
		t.Fatal("3 CPUs past a limit of 2 not refused")
	}
	a.Limits.CPUs, a.Quota = 2, nil
	if key.refuses(a) == "" {
		t.Fatal("no run-time limit under a policy of 10h not refused")
	}
}

func TestPolicyDiffAndCanonical(t *testing.T) {
	a := PolicyDocument{Version: 1, Users: map[string]Policy{"alice": {Hosts: []string{"b.example", "a.example"}}}}
	b := PolicyDocument{Version: 1, Users: map[string]Policy{"alice": {Hosts: []string{"a.example", "b.example", "a.example"}}}}
	_, sa := a.canonical()
	_, sb := b.canonical()
	if sa != sb {
		t.Fatal("the same grants in another order hash differently")
	}
	c := PolicyDocument{Version: 1, Users: map[string]Policy{"alice": {Hosts: []string{"a.example"}, Docker: true}}}
	c.canonical()
	got := strings.Join(diffLines(a.lines(), c.lines()), "\n")
	want := "+ users[alice].docker: true\n- users[alice].hosts: b.example"
	if got != want {
		t.Fatalf("diff:\n%s\nwant:\n%s", got, want)
	}
	var none *PolicyDocument
	if d := diffLines(none.lines(), a.lines()); len(d) != 3 {
		t.Fatalf("diff from no policy: %q", d)
	}
}

func TestWholeMBReadsHelmFloats(t *testing.T) {
	var l PolicyLimits
	if err := json.Unmarshal([]byte(`{"memory_mb":1.048576e+06,"disk_mb":20480}`), &l); err != nil || l.MemoryMB != 1048576 || l.DiskMB != 20480 {
		t.Fatalf("%+v %v", l, err)
	}
	if err := json.Unmarshal([]byte(`{"memory_mb":1.5}`), &l); err == nil {
		t.Fatal("1.5 MB accepted")
	}
}
