package main

import (
	"fmt"
	"io"
	"log/syslog"
	"os"
)

// openAuditLog opens --audit-log: "" for none, "syslog" for the local syslog
// (facility auth, tag cairnd-audit, one message per action), else a file the
// engine appends to (created 0600, as it may name what agents did).
func openAuditLog(v string) (io.Writer, func(), error) {
	switch v {
	case "":
		return nil, func() {}, nil
	case "syslog":
		w, err := syslog.New(syslog.LOG_AUTH|syslog.LOG_INFO, "cairnd-audit")
		if err != nil {
			return nil, nil, fmt.Errorf("--audit-log syslog: %w", err)
		}
		return lineWriter{w}, func() { w.Close() }, nil
	}
	f, err := os.OpenFile(v, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("--audit-log: %w", err)
	}
	return f, func() { f.Close() }, nil
}

// lineWriter sends each line of a write as its own message: syslog takes one
// action per message.
type lineWriter struct{ w io.Writer }

func (l lineWriter) Write(p []byte) (int, error) {
	start := 0
	for i, c := range p {
		if c == '\n' {
			if _, err := l.w.Write(p[start:i]); err != nil {
				return start, err
			}
			start = i + 1
		}
	}
	if start < len(p) {
		if _, err := l.w.Write(p[start:]); err != nil {
			return start, err
		}
	}
	return len(p), nil
}
