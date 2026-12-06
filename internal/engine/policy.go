package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/AQLD/cairn/internal/runtime"
	"github.com/AQLD/cairn/internal/store"
)

// Policies (docs/design/policy.md): an admin says what the workspaces a key
// makes may be given (hosts, MCP servers and tools, secrets, Docker), per
// key, per company user, or as the engine's default. Create, copy and adopt
// check the caller's policy before anything else, so a refusal never depends
// on what the runtime could have done.

// ErrForbidden means the caller's policy does not allow what was asked.
var ErrForbidden = errors.New("forbidden")

// Policy is what workspaces may be given. Empty lists allow nothing; "*"
// allows anything (in Hosts, also a network with no allow-list).
type Policy struct {
	Hosts   []string   `json:"hosts"`
	MCP     []MCPGrant `json:"mcp"`
	Secrets []string   `json:"secrets"`
	Docker  bool       `json:"docker"`
}

// MCPGrant is an MCP server workspaces may declare (URL "*": any) and the
// tools they may list for it (a "*" tool: any, and declaring "*").
type MCPGrant struct {
	URL   string   `json:"url"`
	Tools []string `json:"tools"`
}

// PolicyEntry is a policy with whom it is for: "key:ID", "user:NAME" or
// "default".
type PolicyEntry struct {
	For       string `json:"for"`
	Policy    Policy `json:"policy"`
	UpdatedAt string `json:"updated_at"`
}

// Policies lists every policy, and the keys still on the rule from before
// policies existed.
type Policies struct {
	Policies []PolicyEntry `json:"policies"`
	// Legacy keys were made before this engine had policies and, with no
	// policy of their own and no default, are not limited.
	Legacy []string `json:"legacy_keys"`
}

const (
	policyDefault = "default"
	policyKey     = "key:"
	policyUser    = "user:"
)

func (p Policy) validate() error {
	for _, h := range p.Hosts {
		if h == "*" {
			continue
		}
		if _, err := runtime.ParseEgress([]string{h}); err != nil {
			return fmt.Errorf("%w: policy host: %v", ErrInvalid, err)
		}
	}
	for _, g := range p.MCP {
		if g.URL != "*" {
			if err := validateMCP([]MCPServer{{Name: "policy", URL: g.URL, Tools: []string{"*"}}}); err != nil {
				return fmt.Errorf("%w: policy MCP url %q: want the server's http(s) endpoint, or *", ErrInvalid, g.URL)
			}
		}
		for _, t := range g.Tools {
			if strings.TrimSpace(t) == "" {
				return fmt.Errorf("%w: policy MCP %s: an empty tool name", ErrInvalid, g.URL)
			}
		}
	}
	for _, s := range p.Secrets {
		if s != "*" && !validSecretName(s) {
			return fmt.Errorf("%w: policy secret %q: not a secret name", ErrInvalid, s)
		}
	}
	return nil
}

func (e *Engine) policySubject(ctx context.Context, subject string) error {
	switch {
	case subject == policyDefault:
		return nil
	case strings.HasPrefix(subject, policyKey):
		k, err := e.store.GetAPIKey(ctx, strings.TrimPrefix(subject, policyKey))
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: no key %s", ErrNotFound, strings.TrimPrefix(subject, policyKey))
		}
		if err != nil {
			return err
		}
		if k.Scope == ScopeAdmin {
			return fmt.Errorf("%w: %s is an admin key: admins set policies and are not held to them", ErrInvalid, k.ID)
		}
		return nil
	case strings.HasPrefix(subject, policyUser):
		return validUser(strings.TrimPrefix(subject, policyUser))
	}
	return fmt.Errorf("%w: a policy is for \"key:ID\", \"user:NAME\" or \"default\", not %q", ErrInvalid, subject)
}

// SetPolicy gives a key, a user or the engine (default) a policy. Only
// admins reach it (the API's scope check).
func (e *Engine) SetPolicy(ctx context.Context, subject string, p Policy) (PolicyEntry, error) {
	if err := e.policySubject(ctx, subject); err != nil {
		return PolicyEntry{}, err
	}
	if err := p.validate(); err != nil {
		return PolicyEntry{}, err
	}
	b, _ := json.Marshal(p)
	now := e.cfg.Now()
	if err := e.store.PutPolicy(ctx, store.Policy{Subject: subject, JSON: string(b), UpdatedAt: now}); err != nil {
		return PolicyEntry{}, err
	}
	e.note(ctx, "", "policy_set", "policy for "+subject+" set", nil, map[string]any{"for": subject, "policy": p})
	return PolicyEntry{For: subject, Policy: p, UpdatedAt: now.UTC().Format("2006-01-02T15:04:05Z")}, nil
}

// DeletePolicy removes a policy: its subject falls back to the next rule.
func (e *Engine) DeletePolicy(ctx context.Context, subject string) error {
	err := e.store.DeletePolicy(ctx, subject)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: no policy for %s", ErrNotFound, subject)
	}
	if err == nil {
		e.note(ctx, "", "policy_delete", "policy for "+subject+" removed", nil, map[string]any{"for": subject})
	}
	return err
}

// ListPolicies returns every policy and the keys not yet held to one.
func (e *Engine) ListPolicies(ctx context.Context) (Policies, error) {
	list, err := e.store.ListPolicies(ctx)
	if err != nil {
		return Policies{}, err
	}
	out := Policies{Policies: []PolicyEntry{}, Legacy: []string{}}
	hasDefault := false
	keyed := map[string]bool{}
	for _, sp := range list {
		var p Policy
		if err := json.Unmarshal([]byte(sp.JSON), &p); err != nil {
			return Policies{}, fmt.Errorf("policy for %s: %w", sp.Subject, err)
		}
		out.Policies = append(out.Policies, PolicyEntry{For: sp.Subject, Policy: p, UpdatedAt: sp.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")})
		hasDefault = hasDefault || sp.Subject == policyDefault
		keyed[strings.TrimPrefix(sp.Subject, policyKey)] = strings.HasPrefix(sp.Subject, policyKey)
	}
	if !hasDefault {
		keys, err := e.store.ListAPIKeys(ctx)
		if err != nil {
			return Policies{}, err
		}
		for _, k := range keys {
			if k.Legacy && k.RevokedAt.IsZero() && k.Scope != ScopeAdmin && !keyed[k.ID] {
				out.Legacy = append(out.Legacy, k.ID)
			}
		}
	}
	return out, nil
}

// asked is what a workspace is being given, as a policy checks it.
type asked struct {
	Network bool
	Egress  []string
	Secrets []string
	MCP     []MCPServer
	Docker  bool
}

func askedOf(s Spec) asked {
	return asked{Network: s.Network, Egress: s.Egress, Secrets: s.Secrets, MCP: s.MCP, Docker: s.Docker}
}

// openNetwork: network on and nothing limiting it (MCP servers alone limit it
// to those servers).
func (a asked) openNetwork() bool {
	return (a.Network || len(a.Secrets) > 0) && len(a.Egress) == 0 && len(a.MCP) == 0
}

// rule is one policy to check against, and how to name it in a refusal.
type rule struct {
	name    string
	policy  *Policy // nil: the built-in rule
	legacy  bool    // the built-in rule for keys made before policies: nothing refused
	subject string
}

// rulesFor returns the policies that hold for the caller making a workspace
// for user: its key's (or the default, or the built-in rule), and the user's.
func (e *Engine) rulesFor(ctx context.Context, user string) ([]rule, error) {
	c, ok := CallerOf(ctx)
	if !ok || c.KeyID == "" || c.Scope == ScopeAdmin {
		return nil, nil // the operator or an admin: they set policies
	}
	var out []rule
	load := func(subject string) (*Policy, error) {
		sp, err := e.store.GetPolicy(ctx, subject)
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var p Policy
		if err := json.Unmarshal([]byte(sp.JSON), &p); err != nil {
			return nil, fmt.Errorf("policy for %s: %w", subject, err)
		}
		return &p, nil
	}
	if p, err := load(policyKey + c.KeyID); err != nil {
		return nil, err
	} else if p != nil {
		out = append(out, rule{name: "key " + c.KeyID + "'s policy", policy: p, subject: policyKey + c.KeyID})
	} else if p, err := load(policyDefault); err != nil {
		return nil, err
	} else if p != nil {
		out = append(out, rule{name: "the default policy", policy: p, subject: policyDefault})
	} else {
		k, err := e.store.GetAPIKey(ctx, c.KeyID)
		if err != nil {
			return nil, err
		}
		out = append(out, rule{name: "the built-in rule for keys without a policy", legacy: k.Legacy, subject: "built-in"})
	}
	if user != "" {
		if p, err := load(policyUser + user); err != nil {
			return nil, err
		} else if p != nil {
			out = append(out, rule{name: "user " + user + "'s policy", policy: p, subject: policyUser + user})
		}
	}
	return out, nil
}

// checkPolicy refuses (ErrForbidden, and a policy_refused audit event) a
// workspace setting the caller's policies do not allow. op is "create",
// "copy", "adopt" or "mcp_change"; ws the workspace it is about, if any.
func (e *Engine) checkPolicy(ctx context.Context, op, ws, user string, a asked) error {
	rules, err := e.rulesFor(ctx, user)
	if err != nil {
		return err
	}
	for _, r := range rules {
		what := r.refuses(a)
		if what == "" {
			continue
		}
		err := fmt.Errorf("%w: %s does not allow %s (an admin sets policies: cairn policy)", ErrForbidden, r.name, what)
		e.note(ctx, ws, "policy_refused", fmt.Sprintf("%s refused: %s", op, what), err,
			map[string]any{"operation": op, "policy": r.subject, "refused": what, "user": user})
		return err
	}
	return nil
}

// refuses names the first thing a rule does not allow, or "".
func (r rule) refuses(a asked) string {
	if r.policy == nil {
		if r.legacy {
			return ""
		}
		if a.Docker {
			return "Docker in a workspace"
		}
		for _, s := range a.MCP {
			if slices.Contains(s.Tools, "*") {
				return fmt.Sprintf("every tool (\"*\") on MCP server %s", s.Name)
			}
		}
		return ""
	}
	p := r.policy
	anyHost := slices.Contains(p.Hosts, "*")
	if a.openNetwork() && !anyHost {
		return "a network with no allow-list (it needs hosts [\"*\"])"
	}
	if !anyHost {
		for _, h := range a.Egress {
			if !hostCovered(p.Hosts, h) {
				return fmt.Sprintf("host %s on the allow-list", h)
			}
		}
	}
	for _, s := range a.MCP {
		g := p.grantFor(s.URL)
		if g == nil {
			return fmt.Sprintf("MCP server %s at %s", s.Name, s.URL)
		}
		if slices.Contains(g.Tools, "*") {
			continue
		}
		for _, t := range s.Tools {
			if t == "*" {
				return fmt.Sprintf("every tool (\"*\") on MCP server %s", s.Name)
			}
			if !slices.Contains(g.Tools, t) {
				return fmt.Sprintf("tool %s on MCP server %s", t, s.Name)
			}
		}
	}
	if !slices.Contains(p.Secrets, "*") {
		names := slices.Clone(a.Secrets)
		for _, s := range a.MCP {
			if s.Secret != "" {
				names = append(names, s.Secret)
			}
		}
		for _, n := range names {
			if !slices.Contains(p.Secrets, n) {
				return fmt.Sprintf("secret %s", n)
			}
		}
	}
	if a.Docker && !p.Docker {
		return "Docker in a workspace"
	}
	return ""
}

func (p *Policy) grantFor(url string) *MCPGrant {
	for i := range p.MCP {
		if p.MCP[i].URL == url {
			return &p.MCP[i]
		}
	}
	for i := range p.MCP {
		if p.MCP[i].URL == "*" {
			return &p.MCP[i]
		}
	}
	return nil
}

// hostCovered reports whether an allow-list entry is inside one of the
// policy's: the same name, a name (or narrower wildcard) under a "*."
// entry, an address or range inside a range.
func hostCovered(policy []string, entry string) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".")) }
	h := norm(entry)
	for _, raw := range policy {
		p := norm(raw)
		switch {
		case p == h:
			return true
		case strings.HasPrefix(p, "*."):
			suffix := p[1:] // ".corp.example"
			name := strings.TrimPrefix(h, "*")
			if strings.HasSuffix(name, suffix) && len(name) > len(suffix) {
				return true
			}
		case strings.Contains(p, "/") || isIPv4(p):
			pp, err := prefixOf(p)
			if err != nil {
				continue
			}
			hp, err := prefixOf(h)
			if err != nil {
				continue
			}
			if pp.Bits() <= hp.Bits() && pp.Contains(hp.Addr()) {
				return true
			}
		}
	}
	return false
}

func isIPv4(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is4()
}

func prefixOf(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}
