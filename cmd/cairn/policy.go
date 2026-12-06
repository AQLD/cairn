package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/AQLD/cairn/client"
)

const policyUsage = "usage: cairn policy set (--key ID | --user U | --default) [--host H]... [--mcp URL=TOOL,TOOL]... [--secret NAME]... [--docker] | policy ls | policy rm (--key ID | --user U | --default)"

// cmdPolicy: what the workspaces a key makes may be given (admin only;
// docs/design/policy.md).
func cmdPolicy(ctx context.Context, c *client.Client, args []string) (int, error) {
	if len(args) == 0 {
		return 2, errors.New(policyUsage)
	}
	fs := flag.NewFlagSet("policy "+args[0], flag.ContinueOnError)
	key := fs.String("key", "", "the key the policy is for")
	user := fs.String("user", "", "the company user the policy is for, whichever key acts for them")
	def := fs.Bool("default", false, "the engine's default, for every key without its own policy")
	var hosts, mcps, secrets stringList
	fs.Var(&hosts, "host", "an allow-list entry workspaces may use (a name, *.domain, an IPv4 address or range; * for any, the open network included); repeat")
	fs.Var(&mcps, "mcp", "an MCP server workspaces may declare and its tools: URL=TOOL,TOOL (URL * for any server, TOOL * for any tool); repeat")
	fs.Var(&secrets, "secret", "a secret or credential workspaces may use (* for any); repeat")
	docker := fs.Bool("docker", false, "workspaces may run Docker")
	subject := func() (string, error) {
		n := 0
		s := ""
		if *key != "" {
			n, s = n+1, client.KeyPolicy(*key)
		}
		if *user != "" {
			n, s = n+1, client.UserPolicy(*user)
		}
		if *def {
			n, s = n+1, client.DefaultPolicy
		}
		if n != 1 {
			return "", errors.New("name exactly one of --key, --user or --default")
		}
		return s, nil
	}
	switch args[0] {
	case "set":
		if err := fs.Parse(args[1:]); err != nil {
			return 2, err
		}
		s, err := subject()
		if err != nil {
			return 2, err
		}
		p := client.Policy{Hosts: hosts, Secrets: secrets, Docker: *docker}
		for _, m := range mcps {
			url, tools, ok := strings.Cut(m, "=")
			if !ok || url == "" {
				return 2, fmt.Errorf("--mcp %q: want URL=TOOL,TOOL", m)
			}
			g := client.MCPGrant{URL: url, Tools: []string{}}
			for _, t := range strings.Split(tools, ",") {
				if t = strings.TrimSpace(t); t != "" {
					g.Tools = append(g.Tools, t)
				}
			}
			p.MCP = append(p.MCP, g)
		}
		got, err := c.SetPolicy(ctx, s, p)
		if err != nil {
			return 1, err
		}
		printPolicy(os.Stdout, *got)
	case "ls":
		if len(args) != 1 {
			return 2, errors.New(policyUsage)
		}
		list, err := c.ListPolicies(ctx)
		if err != nil {
			return 1, err
		}
		for _, p := range list.Policies {
			printPolicy(os.Stdout, p)
		}
		if len(list.LegacyKeys) > 0 {
			fmt.Printf("not limited (made before policies; set a default or their own to limit them): %s\n", strings.Join(list.LegacyKeys, ", "))
		}
	case "rm":
		if err := fs.Parse(args[1:]); err != nil {
			return 2, err
		}
		s, err := subject()
		if err != nil {
			return 2, err
		}
		if err := c.DeletePolicy(ctx, s); err != nil {
			return 1, err
		}
	default:
		return 2, errors.New(policyUsage)
	}
	return 0, nil
}

func printPolicy(w *os.File, p client.PolicyEntry) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	none := func(l []string) string {
		if len(l) == 0 {
			return "(none)"
		}
		return strings.Join(l, ", ")
	}
	fmt.Fprintf(tw, "%s\n", p.For)
	fmt.Fprintf(tw, "  hosts\t%s\n", none(p.Policy.Hosts))
	if len(p.Policy.MCP) == 0 {
		fmt.Fprintf(tw, "  mcp\t(none)\n")
	}
	for _, g := range p.Policy.MCP {
		fmt.Fprintf(tw, "  mcp\t%s: %s\n", g.URL, none(g.Tools))
	}
	fmt.Fprintf(tw, "  secrets\t%s\n", none(p.Policy.Secrets))
	fmt.Fprintf(tw, "  docker\t%v\n", p.Policy.Docker)
	tw.Flush()
}
