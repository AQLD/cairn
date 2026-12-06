package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/AQLD/cairn/internal/disk"
	"github.com/AQLD/cairn/internal/runtime"
	"github.com/AQLD/cairn/internal/store"
)

// Policies (docs/design/policy.md): the platform team keeps one document in
// git saying what the workspaces each key and each company user may be given
// (hosts, MCP servers and tools, credentials, Docker, limits), and applies it
// (`cairn apply -f agents.yaml`, or a file the engine reads: the Helm
// chart's ConfigMap). The applied document is the only grant: a request can
// ask for less than it allows, never more. Create, copy and adopt check it
// before anything else, so a refusal never depends on the runtime.

// ErrForbidden means the caller's policy does not allow what was asked.
var ErrForbidden = errors.New("forbidden")

// PolicyDocument is what a platform team applies.
type PolicyDocument struct {
	Version int `json:"version"`
	// Default holds every key with no entry of its own.
	Default *Policy `json:"default,omitempty"`
	// Users hold every key acting for that user (by the company's ID for
	// them), together with the key's own entry or the default.
	Users map[string]Policy `json:"users,omitempty"`
	// Keys by name or ID.
	Keys map[string]Policy `json:"keys,omitempty"`
}

// Policy is what workspaces may be given. Empty lists allow nothing; "*"
// allows anything (in Hosts, also a network with no allow-list).
type Policy struct {
	Hosts       []string      `json:"hosts,omitempty"`
	MCP         []MCPGrant    `json:"mcp,omitempty"`
	Credentials []string      `json:"credentials,omitempty"` // secrets and users' credentials, by name
	Docker      bool          `json:"docker,omitempty"`
	Limits      *PolicyLimits `json:"limits,omitempty"`
}

// MCPGrant is an MCP server workspaces may declare (URL "*": any) and the
// tools they may list for it (a "*" tool: any, and declaring "*").
type MCPGrant struct {
	URL   string   `json:"url"`
	Tools []string `json:"tools"`
}

// PolicyLimits are the most a workspace may have (zero: no limit). A request
// that names none gets these.
type PolicyLimits struct {
	CPUs     float64 `json:"cpus,omitempty"`
	MemoryMB WholeMB `json:"memory_mb,omitempty"`
	DiskMB   WholeMB `json:"disk_mb,omitempty"`
	RunHours float64 `json:"run_hours,omitempty"` // run-time quota per workspace
}

// WholeMB is a size in MB that also reads as a JSON float, which is how Helm's
// toJson writes large numbers (1048576 → 1.048576e+06).
type WholeMB int64

func (m *WholeMB) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	if f != float64(int64(f)) {
		return fmt.Errorf("%s MB: want a whole number", b)
	}
	*m = WholeMB(f)
	return nil
}

// AppliedPolicy is the document in force and who applied it.
type AppliedPolicy struct {
	Document  *PolicyDocument `json:"document"` // nil: none applied yet
	SHA256    string          `json:"sha256,omitempty"`
	AppliedBy string          `json:"applied_by,omitempty"` // a key ID, "operator" or "file:PATH"
	AppliedAt *time.Time      `json:"applied_at,omitempty"`
	Source    string          `json:"source,omitempty"` // "api" or "file:PATH"
	// LegacyKeys were made before policies existed and, with no entry of
	// their own and no default, are not limited.
	LegacyKeys []string `json:"legacy_keys"`
}

// ApplyResult says what an apply changed (or, dry, would change).
type ApplyResult struct {
	Changed bool     `json:"changed"`
	Diff    []string `json:"diff"` // "- path: value" / "+ path: value"
	SHA256  string   `json:"sha256"`
	Applied bool     `json:"applied"` // false for a dry run or no change
}

const policyFileSource = "file:"

func (d *PolicyDocument) validate() error {
	if d.Version != 1 {
		return fmt.Errorf("%w: policy version %d: want version: 1", ErrInvalid, d.Version)
	}
	check := func(where string, p Policy) error {
		if err := p.validate(); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		return nil
	}
	if d.Default != nil {
		if err := check("default", *d.Default); err != nil {
			return err
		}
	}
	for u, p := range d.Users {
		if u == "" {
			return fmt.Errorf("%w: a user entry needs the user's ID", ErrInvalid)
		}
		if err := validUser(u); err != nil {
			return err
		}
		if err := check("users."+u, p); err != nil {
			return err
		}
	}
	for k, p := range d.Keys {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("%w: a key entry needs the key's name or ID", ErrInvalid)
		}
		if err := check("keys."+k, p); err != nil {
			return err
		}
	}
	return nil
}

func (p Policy) validate() error {
	for _, h := range p.Hosts {
		if h == "*" {
			continue
		}
		if _, err := runtime.ParseEgress([]string{h}); err != nil {
			return fmt.Errorf("%w: host: %v", ErrInvalid, err)
		}
	}
	for _, g := range p.MCP {
		if g.URL != "*" {
			if err := validateMCP([]MCPServer{{Name: "policy", URL: g.URL, Tools: []string{"*"}}}); err != nil {
				return fmt.Errorf("%w: MCP url %q: want the server's http(s) endpoint, or *", ErrInvalid, g.URL)
			}
		}
		for _, t := range g.Tools {
			if strings.TrimSpace(t) == "" {
				return fmt.Errorf("%w: MCP %s: an empty tool name", ErrInvalid, g.URL)
			}
		}
	}
	for _, s := range p.Credentials {
		if s != "*" && !validSecretName(s) {
			return fmt.Errorf("%w: credential %q: not a secret or credential name", ErrInvalid, s)
		}
	}
	if l := p.Limits; l != nil && (l.CPUs < 0 || l.MemoryMB < 0 || l.DiskMB < 0 || l.RunHours < 0) {
		return fmt.Errorf("%w: limits cannot be negative", ErrInvalid)
	}
	if l := p.Limits; l != nil && l.DiskMB != 0 && int64(l.DiskMB) < disk.MinSizeMB {
		return fmt.Errorf("%w: limits.disk_mb must be at least %d", ErrInvalid, disk.MinSizeMB)
	}
	return nil
}

// canonical sorts what order does not change, so re-applying the same rules
// in another order changes nothing, and returns its JSON and SHA-256.
func (d *PolicyDocument) canonical() ([]byte, string) {
	norm := func(p *Policy) {
		slices.Sort(p.Hosts)
		p.Hosts = slices.Compact(p.Hosts)
		slices.Sort(p.Credentials)
		p.Credentials = slices.Compact(p.Credentials)
		for i := range p.MCP {
			slices.Sort(p.MCP[i].Tools)
			p.MCP[i].Tools = slices.Compact(p.MCP[i].Tools)
		}
		sort.Slice(p.MCP, func(i, j int) bool { return p.MCP[i].URL < p.MCP[j].URL })
		if p.Limits != nil && *p.Limits == (PolicyLimits{}) {
			p.Limits = nil
		}
	}
	if d.Default != nil {
		norm(d.Default)
	}
	for _, m := range []map[string]Policy{d.Users, d.Keys} {
		for k, p := range m {
			norm(&p)
			m[k] = p
		}
	}
	b, _ := json.Marshal(d) // maps marshal in key order
	h := sha256.Sum256(b)
	return b, hex.EncodeToString(h[:])
}

// lines flattens a document into "path: value" lines, one per grant, for
// diffs a reviewer can read.
func (d *PolicyDocument) lines() []string {
	if d == nil {
		return nil
	}
	var out []string
	add := func(where string, p Policy) {
		for _, h := range p.Hosts {
			out = append(out, where+".hosts: "+h)
		}
		for _, g := range p.MCP {
			out = append(out, fmt.Sprintf("%s.mcp[%s].tools: %s", where, g.URL, strings.Join(g.Tools, ",")))
		}
		for _, c := range p.Credentials {
			out = append(out, where+".credentials: "+c)
		}
		if p.Docker {
			out = append(out, where+".docker: true")
		}
		if l := p.Limits; l != nil {
			for _, f := range []struct {
				n string
				v float64
			}{{"cpus", l.CPUs}, {"memory_mb", float64(l.MemoryMB)}, {"disk_mb", float64(l.DiskMB)}, {"run_hours", l.RunHours}} {
				if f.v != 0 {
					out = append(out, fmt.Sprintf("%s.limits.%s: %g", where, f.n, f.v))
				}
			}
		}
		out = append(out, where+": (entry)") // an entry granting nothing still holds its subject
	}
	if d.Default != nil {
		add("default", *d.Default)
	}
	for u, p := range d.Users {
		add(fmt.Sprintf("users[%s]", u), p)
	}
	for k, p := range d.Keys {
		add(fmt.Sprintf("keys[%s]", k), p)
	}
	sort.Strings(out)
	return out
}

func diffLines(old, new []string) []string {
	in := func(l []string, s string) bool { _, ok := slices.BinarySearch(l, s); return ok }
	out := []string{}
	for _, l := range old {
		if !in(new, l) {
			out = append(out, "- "+l)
		}
	}
	for _, l := range new {
		if !in(old, l) {
			out = append(out, "+ "+l)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i][2:] < out[j][2:] })
	return out
}

func (e *Engine) loadPolicy(ctx context.Context) (*PolicyDocument, store.PolicyDoc, error) {
	sp, err := e.store.GetPolicyDoc(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return nil, sp, nil
	}
	if err != nil {
		return nil, sp, err
	}
	var d PolicyDocument
	if err := json.Unmarshal([]byte(sp.JSON), &d); err != nil {
		return nil, sp, fmt.Errorf("applied policy: %w", err)
	}
	return &d, sp, nil
}

// ApplyPolicy makes doc the policy in force, or with dry only says what it
// would change. base, if set, is the SHA-256 the caller's diff was made
// against: someone else's apply since then is a conflict, not overwritten.
// Applying what is already in force changes nothing and records nothing.
// While the engine reads its policy from a file, the API cannot apply one.
func (e *Engine) ApplyPolicy(ctx context.Context, doc PolicyDocument, dry bool, base string) (ApplyResult, error) {
	if e.cfg.PolicyFile != "" {
		return ApplyResult{}, fmt.Errorf("%w: this engine's policy comes from %s (on Kubernetes, the chart's policy value): change it there", ErrConflict, e.cfg.PolicyFile)
	}
	c, _ := CallerOf(ctx)
	by := c.KeyID
	if by == "" {
		by = OperatorKey
	}
	return e.applyPolicy(ctx, doc, dry, base, "api", by)
}

func (e *Engine) applyPolicy(ctx context.Context, doc PolicyDocument, dry bool, base, source, by string) (ApplyResult, error) {
	e.policyMu.Lock()
	defer e.policyMu.Unlock()
	if err := doc.validate(); err != nil {
		return ApplyResult{}, err
	}
	b, sum := doc.canonical()
	cur, sp, err := e.loadPolicy(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	if base != "" && base != sp.SHA256 && sum != sp.SHA256 {
		return ApplyResult{}, fmt.Errorf("%w: the policy changed since the diff was made (now %.12s): run apply again to see the new diff", ErrConflict, sp.SHA256)
	}
	res := ApplyResult{SHA256: sum, Diff: diffLines(cur.lines(), doc.lines())}
	res.Changed = sum != sp.SHA256
	if dry || !res.Changed {
		return res, nil
	}
	now := e.cfg.Now()
	if err := e.store.PutPolicyDoc(ctx, store.PolicyDoc{JSON: string(b), SHA256: sum, AppliedBy: by, Source: source, AppliedAt: now}); err != nil {
		return ApplyResult{}, err
	}
	res.Applied = true
	e.log.Info("policy applied", "sha256", sum, "by", by, "source", source, "changes", len(res.Diff))
	e.note(ctx, "", "policy_apply", fmt.Sprintf("policy %.12s applied from %s: %d change(s)", sum, source, len(res.Diff)), nil,
		map[string]any{"sha256": sum, "previous": sp.SHA256, "source": source, "applied_by": by, "diff": clipLines(res.Diff, 200)})
	return res, nil
}

func clipLines(l []string, n int) []string {
	if len(l) <= n {
		return l
	}
	return append(slices.Clone(l[:n]), fmt.Sprintf("… %d more", len(l)-n))
}

// Policy returns the document in force and who applied it.
func (e *Engine) Policy(ctx context.Context) (AppliedPolicy, error) {
	d, sp, err := e.loadPolicy(ctx)
	if err != nil {
		return AppliedPolicy{}, err
	}
	out := AppliedPolicy{Document: d, LegacyKeys: []string{}}
	if d != nil {
		at := sp.AppliedAt.UTC()
		out.SHA256, out.AppliedBy, out.AppliedAt, out.Source = sp.SHA256, sp.AppliedBy, &at, sp.Source
	}
	if d == nil || d.Default == nil {
		keys, err := e.store.ListAPIKeys(ctx)
		if err != nil {
			return AppliedPolicy{}, err
		}
		for _, k := range keys {
			if k.Legacy && k.RevokedAt.IsZero() && k.Scope != ScopeAdmin && d.keyEntry(k) == nil {
				out.LegacyKeys = append(out.LegacyKeys, k.ID)
			}
		}
	}
	return out, nil
}

// keyEntry is a key's own entry: by ID, else by name.
func (d *PolicyDocument) keyEntry(k store.APIKey) *Policy {
	if d == nil {
		return nil
	}
	if p, ok := d.Keys[k.ID]; ok {
		return &p
	}
	if p, ok := d.Keys[k.Name]; ok {
		return &p
	}
	return nil
}

// applyPolicyFile applies the engine's policy file; watchPolicyFile, whenever it
// changes (a ConfigMap's mount is updated in place). A file that cannot be
// read or is invalid at start stops the engine; later, the policy in force
// stays and the error is logged and audited.
func (e *Engine) applyPolicyFile(ctx context.Context) error {
	b, err := os.ReadFile(e.cfg.PolicyFile)
	if err != nil {
		return fmt.Errorf("policy file: %w", err)
	}
	var doc PolicyDocument
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("policy file %s: %w (JSON: the Helm chart converts its YAML; elsewhere use cairn apply)", e.cfg.PolicyFile, err)
	}
	src := policyFileSource + e.cfg.PolicyFile
	_, err = e.applyPolicy(ctx, doc, false, "", src, src)
	return err
}

func (e *Engine) watchPolicyFile(ctx context.Context, every time.Duration) {
	var last time.Time
	var lastSize int64 = -1
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		st, err := os.Stat(e.cfg.PolicyFile)
		if err != nil || (st.ModTime().Equal(last) && st.Size() == lastSize) {
			continue
		}
		last, lastSize = st.ModTime(), st.Size()
		if err := e.applyPolicyFile(ctx); err != nil {
			e.log.Error("policy file not applied; the policy in force stays", "err", err)
			e.note(ctx, "", "policy_apply", "policy file not applied: "+err.Error(), nil,
				map[string]any{"source": policyFileSource + e.cfg.PolicyFile, "error": err.Error()})
		}
	}
}

// asked is what a workspace is being given, as a policy checks it.
type asked struct {
	Network bool
	Egress  []string
	Secrets []string
	MCP     []MCPServer
	Docker  bool
	Limits  runtime.Limits
	Quota   *Quota
}

func askedOf(s Spec) asked {
	return asked{Network: s.Network, Egress: s.Egress, Secrets: s.Secrets, MCP: s.MCP, Docker: s.Docker, Limits: s.Limits, Quota: s.Quota}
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
// for user: its key's entry and the user's entry, or with neither the
// default, or the built-in rule.
func (e *Engine) rulesFor(ctx context.Context, user string) ([]rule, error) {
	c, ok := CallerOf(ctx)
	if !ok || c.KeyID == "" || c.Scope == ScopeAdmin {
		return nil, nil // the operator or an admin: they apply policies
	}
	d, _, err := e.loadPolicy(ctx)
	if err != nil {
		return nil, err
	}
	k, err := e.store.GetAPIKey(ctx, c.KeyID)
	if err != nil {
		return nil, err
	}
	// The entries naming this key and this workspace's user both hold; the
	// default stands in only when neither has one, so a user's entry grants
	// what the default does not (and a key's entry still bounds what that
	// key may give any user).
	var out []rule
	if p := d.keyEntry(k); p != nil {
		out = append(out, rule{name: fmt.Sprintf("the policy for key %s (%s)", k.Name, k.ID), policy: p, subject: "keys[" + k.Name + "]"})
	}
	if user != "" && d != nil {
		if p, ok := d.Users[user]; ok {
			out = append(out, rule{name: "the policy for user " + user, policy: &p, subject: "users[" + user + "]"})
		}
	}
	if len(out) == 0 {
		if d != nil && d.Default != nil {
			out = append(out, rule{name: "the default policy", policy: d.Default, subject: "default"})
		} else {
			out = append(out, rule{name: "the built-in rule for keys without a policy", legacy: k.Legacy, subject: "built-in"})
		}
	}
	return out, nil
}

// checkPolicy refuses (ErrForbidden, and a policy_refused audit event) a
// workspace setting the caller's policies do not allow. op is "create",
// "copy", "adopt" or "mcp_change"; ws the workspace it is about, if any.
// With fill, limits the request leaves at zero are set to the policies'.
func (e *Engine) checkPolicy(ctx context.Context, op, ws, user string, a asked, fill *CreateRequest) error {
	rules, err := e.rulesFor(ctx, user)
	if err != nil {
		return err
	}
	if fill != nil {
		fillLimits(rules, fill)
		a.Limits, a.Quota = fill.Limits, fill.Quota
	}
	for _, r := range rules {
		what := r.refuses(a)
		if what == "" {
			continue
		}
		err := fmt.Errorf("%w: %s does not allow %s (the platform team grants access in the applied policy: cairn apply)", ErrForbidden, r.name, what)
		e.note(ctx, ws, "policy_refused", fmt.Sprintf("%s refused: %s", op, what), err,
			map[string]any{"operation": op, "policy": r.subject, "refused": what, "user": user})
		return err
	}
	return nil
}

// fillLimits gives a request that names no limit the smallest the rules
// allow, so it fits every one of them.
func fillLimits(rules []rule, req *CreateRequest) {
	lower := func(cur, v float64) float64 {
		if v > 0 && (cur == 0 || v < cur) {
			return v
		}
		return cur
	}
	var l PolicyLimits
	for _, r := range rules {
		if r.policy == nil || r.policy.Limits == nil {
			continue
		}
		p := r.policy.Limits
		l.CPUs = lower(l.CPUs, p.CPUs)
		l.MemoryMB = WholeMB(lower(float64(l.MemoryMB), float64(p.MemoryMB)))
		l.DiskMB = WholeMB(lower(float64(l.DiskMB), float64(p.DiskMB)))
		l.RunHours = lower(l.RunHours, p.RunHours)
	}
	if req.Limits.CPUs == 0 {
		req.Limits.CPUs = l.CPUs
	}
	if req.Limits.MemoryMB == 0 {
		req.Limits.MemoryMB = int64(l.MemoryMB)
	}
	if req.Limits.DiskMB == 0 {
		req.Limits.DiskMB = int64(l.DiskMB)
	}
	if l.RunHours > 0 && (req.Quota == nil || req.Quota.RunSeconds == 0) {
		req.Quota = &Quota{RunSeconds: int64(l.RunHours * 3600)}
	}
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
	if !slices.Contains(p.Credentials, "*") {
		names := slices.Clone(a.Secrets)
		for _, s := range a.MCP {
			if s.Secret != "" {
				names = append(names, s.Secret)
			}
		}
		for _, n := range names {
			if !slices.Contains(p.Credentials, n) {
				return fmt.Sprintf("credential %s", n)
			}
		}
	}
	if a.Docker && !p.Docker {
		return "Docker in a workspace"
	}
	if l := p.Limits; l != nil {
		switch {
		case l.CPUs > 0 && (a.Limits.CPUs == 0 || a.Limits.CPUs > l.CPUs):
			return fmt.Sprintf("%g CPUs (at most %g)", a.Limits.CPUs, l.CPUs)
		case l.MemoryMB > 0 && (a.Limits.MemoryMB == 0 || a.Limits.MemoryMB > int64(l.MemoryMB)):
			return fmt.Sprintf("%d MB of memory (at most %d)", a.Limits.MemoryMB, l.MemoryMB)
		case l.DiskMB > 0 && (a.Limits.DiskMB == 0 || a.Limits.DiskMB > int64(l.DiskMB)):
			return fmt.Sprintf("%d MB of disk (at most %d)", a.Limits.DiskMB, l.DiskMB)
		case l.RunHours > 0 && (a.Quota == nil || a.Quota.RunSeconds == 0 || float64(a.Quota.RunSeconds) > l.RunHours*3600):
			run := "no run-time limit"
			if a.Quota != nil && a.Quota.RunSeconds > 0 {
				run = fmt.Sprintf("%gh of run time", float64(a.Quota.RunSeconds)/3600)
			}
			return fmt.Sprintf("%s (at most %gh)", run, l.RunHours)
		}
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
