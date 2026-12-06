package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/AQLD/cairn/client"
)

// The policy (docs/design/policy.md): a platform team keeps one file in git
// saying what each key's and user's workspaces may be given, and applies it.

const applyUsage = "usage: cairn apply -f FILE [--diff] [--yes]"

// readPolicyFile reads a policy document, YAML or JSON (YAML's subset).
// Unknown fields are refused: a misspelt grant must not pass as no grant.
func readPolicyFile(path string) (client.PolicyDocument, error) {
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return client.PolicyDocument{}, err
	}
	var doc client.PolicyDocument
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return client.PolicyDocument{}, fmt.Errorf("%s: %w", path, err)
	}
	return doc, nil
}

// cmdApply shows what the file changes, then applies it once confirmed (or
// with --yes, for CI). The same file again changes nothing.
func cmdApply(ctx context.Context, c *client.Client, args []string) (int, error) {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	file := fs.String("f", "", "the policy file (YAML or JSON; - for stdin)")
	only := fs.Bool("diff", false, "show what would change, change nothing")
	yes := fs.Bool("yes", false, "apply without asking (CI)")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if *file == "" || fs.NArg() != 0 {
		return 2, errors.New(applyUsage)
	}
	doc, err := readPolicyFile(*file)
	if err != nil {
		return 1, err
	}
	cur, err := c.Policy(ctx)
	if err != nil {
		return 1, err
	}
	d, err := c.DiffPolicy(ctx, doc)
	if err != nil {
		return 1, err
	}
	if !d.Changed {
		fmt.Printf("no changes: the policy in force is already %.12s\n", d.SHA256)
		return 0, nil
	}
	for _, l := range d.Diff {
		fmt.Println(l)
	}
	if len(d.Diff) == 0 {
		fmt.Println("(same grants, written differently)")
	}
	if *only {
		return 0, nil
	}
	if !*yes {
		if st, err := os.Stdin.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
			return 1, errors.New("not applied: confirm on a terminal, or pass --yes")
		}
		fmt.Print("apply? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return 1, errors.New("not applied")
		}
	}
	res, err := c.ApplyPolicy(ctx, doc, cur.SHA256)
	if err != nil {
		return 1, err
	}
	fmt.Printf("applied %.12s (%d change(s)); recorded in the audit\n", res.SHA256, len(res.Diff))
	return 0, nil
}

// cmdPolicy prints the policy in force, as YAML to keep in git.
func cmdPolicy(ctx context.Context, c *client.Client, args []string) (int, error) {
	if len(args) != 0 {
		return 2, errors.New("usage: cairn policy   (change it with: cairn apply -f FILE)")
	}
	p, err := c.Policy(ctx)
	if err != nil {
		return 1, err
	}
	if p.Document == nil {
		fmt.Println("# no policy applied: keys made before policies are not limited; newer keys get no Docker and no \"*\" tools")
	} else {
		fmt.Printf("# %.12s applied by %s from %s at %s\n", p.SHA256, p.AppliedBy, p.Source, p.AppliedAt.Local().Format("2006-01-02 15:04:05"))
		out, err := yaml.Marshal(p.Document)
		if err != nil {
			return 1, err
		}
		os.Stdout.Write(out)
	}
	if len(p.LegacyKeys) > 0 {
		fmt.Printf("# not limited (made before policies; give them an entry or set a default): %s\n", strings.Join(p.LegacyKeys, ", "))
	}
	return 0, nil
}
