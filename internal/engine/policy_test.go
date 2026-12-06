package engine

import "testing"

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
	p := &Policy{Hosts: []string{"pypi.org"}, MCP: []MCPGrant{{URL: "https://t.example/mcp", Tools: []string{"search"}}}, Secrets: []string{"TOK"}}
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
	any := rule{policy: &Policy{Hosts: []string{"*"}, MCP: []MCPGrant{{URL: "*", Tools: []string{"*"}}}, Secrets: []string{"*"}, Docker: true}}
	if w := any.refuses(asked{Network: true, Docker: true, Secrets: []string{"A"}, MCP: []MCPServer{{Name: "t", URL: "https://x/mcp", Tools: []string{"*"}}}}); w != "" {
		t.Errorf("an allow-everything policy refused %s", w)
	}
	if w := (rule{legacy: true}).refuses(asked{Docker: true}); w != "" {
		t.Errorf("the pre-policy rule refused %s", w)
	}
}
