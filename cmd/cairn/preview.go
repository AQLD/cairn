package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/AQLD/cairn/client"
)

// cairn preview WORKSPACE PORT [--for DURATION]: print a preview link.
func runPreview(ctx context.Context, c *client.Client, args []string) (int, error) {
	fs := flag.NewFlagSet("preview", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ttl := fs.Duration("for", 0, "how long the link works (default 8h, at most 168h)")
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		args = fs.Args()
		if len(args) > 0 {
			pos, args = append(pos, args[0]), args[1:]
		}
	}
	usage := errors.New("usage: cairn preview WORKSPACE PORT [--for 8h]")
	if len(pos) != 2 {
		return 2, usage
	}
	port, err := strconv.Atoi(pos[1])
	if err != nil {
		return 2, usage
	}
	p, err := c.CreatePreview(ctx, pos[0], port, *ttl)
	if err != nil {
		return 1, err
	}
	fmt.Println(p.URL)
	fmt.Fprintf(os.Stderr, "works until %s; anyone with the link can open port %d of %s\n", p.Expires.Local().Format(time.DateTime), p.Port, p.Workspace)
	return 0, nil
}
