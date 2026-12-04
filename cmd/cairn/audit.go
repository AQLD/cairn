package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/AQLD/cairn/client"
)

// cairn audit [--since 24h] [--until TIME] [--workspace WS] [--key KEY]
// [--kind K] [--last N | -n N] [--format table|csv|jsonl]
//
// What was done, by whom, across every workspace and the engine itself
// (keys, secrets): the engine's audit, which needs an admin token.
func runAudit(ctx context.Context, c *client.Client, args []string) (int, error) {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	since := fs.String("since", "24h", `from this time (RFC 3339) or this long ago ("24h", "30m"); "" for the start`)
	until := fs.String("until", "", "before this time (RFC 3339)")
	ws := fs.String("workspace", "", "only this workspace's events")
	key := fs.String("key", "", `only what this key did (a key ID, or "operator" for the engine's token)`)
	kind := fs.String("kind", "", `only this kind (exec, secret_call, egress_denied, …; "session_*" for a prefix)`)
	n := fs.Int("n", 10000, "at most this many events, oldest first")
	last := fs.Int("last", 0, "only the newest N events")
	format := fs.String("format", "table", "table, csv or jsonl")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, errors.New("usage: cairn audit [--since 24h] [--until TIME] [--workspace WS] [--key KEY] [--kind K] [--last N | -n N] [--format table|csv|jsonl]")
	}
	q := client.EventQuery{Kind: *kind, Workspace: *ws, Limit: 1000}
	var err error
	if q.Since, err = auditTime(*since, true); err != nil {
		return 2, fmt.Errorf("--since: %w", err)
	}
	if q.Until, err = auditTime(*until, false); err != nil {
		return 2, fmt.Errorf("--until: %w", err)
	}
	var w auditWriter
	switch *format {
	case "table":
		w = newAuditTable(os.Stdout)
	case "csv":
		w = newAuditCSV(os.Stdout)
	case "jsonl":
		enc := json.NewEncoder(os.Stdout)
		w = auditFunc(func(ev client.Event) error { return enc.Encode(ev) })
	default:
		return 2, fmt.Errorf("--format must be table, csv or jsonl, not %q", *format)
	}
	if *last > 0 {
		q.Last = *last
		evs, err := c.Audit(ctx, *key, q)
		if err != nil {
			return 1, err
		}
		for _, ev := range evs {
			if err := w.Write(ev); err != nil {
				return 1, err
			}
		}
		return 0, w.Close()
	}
	// page through: the engine returns at most 1000 at a time
	for left := *n; left > 0; {
		q.Limit = min(1000, left)
		evs, err := c.Audit(ctx, *key, q)
		if err != nil {
			return 1, err
		}
		for _, ev := range evs {
			if err := w.Write(ev); err != nil {
				return 1, err
			}
		}
		left -= len(evs)
		if len(evs) < q.Limit {
			break
		}
		q.After = evs[len(evs)-1].ID
	}
	return 0, w.Close()
}

// auditTime reads a time, or for --since a duration back from now.
func auditTime(v string, ago bool) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 && ago {
		return time.Now().Add(-d), nil
	}
	if ago {
		return time.Time{}, fmt.Errorf("%q is neither an RFC 3339 time nor a duration such as 24h", v)
	}
	return time.Time{}, fmt.Errorf("%q is not an RFC 3339 time", v)
}

type auditWriter interface {
	Write(client.Event) error
	Close() error
}

type auditFunc func(client.Event) error

func (f auditFunc) Write(ev client.Event) error { return f(ev) }
func (auditFunc) Close() error                  { return nil }

// auditColumns are what a table and a CSV show of an event.
var auditColumns = []string{"time", "key", "workspace", "kind", "summary", "error", "request"}

func auditRow(ev client.Event) []string {
	return []string{ev.Time.UTC().Format(time.RFC3339Nano), cmpOr(ev.Key, "-"), cmpOr(ev.WorkspaceID, "-"),
		ev.Kind, ev.Summary, ev.Error, ev.RequestID}
}

func cmpOr(v, or string) string {
	if v == "" {
		return or
	}
	return v
}

type auditTable struct {
	tw   *tabwriter.Writer
	rows int
}

func newAuditTable(out io.Writer) *auditTable {
	t := &auditTable{tw: tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)}
	fmt.Fprintln(t.tw, "TIME\tKEY\tWORKSPACE\tKIND\tWHAT\tERROR")
	return t
}

func (t *auditTable) Write(ev client.Event) error {
	r := auditRow(ev)
	// one line per event: refusals and failures stand out by their error
	summary := strings.ReplaceAll(r[4], "\n", " ")
	errText := strings.ReplaceAll(r[5], "\n", " ")
	if len(errText) > 60 {
		errText = errText[:57] + "..."
	}
	t.rows++
	_, err := fmt.Fprintf(t.tw, "%s\t%s\t%s\t%s\t%s\t%s\n", ev.Time.Local().Format(time.DateTime), r[1], r[2], r[3], summary, errText)
	return err
}

func (t *auditTable) Close() error {
	if err := t.tw.Flush(); err != nil {
		return err
	}
	if t.rows == 0 {
		fmt.Fprintln(os.Stderr, "no events match")
	}
	return nil
}

type auditCSV struct{ w *csv.Writer }

func newAuditCSV(out io.Writer) *auditCSV {
	c := &auditCSV{w: csv.NewWriter(out)}
	_ = c.w.Write(auditColumns)
	return c
}

func (c *auditCSV) Write(ev client.Event) error { return c.w.Write(auditRow(ev)) }

func (c *auditCSV) Close() error {
	c.w.Flush()
	return c.w.Error()
}
