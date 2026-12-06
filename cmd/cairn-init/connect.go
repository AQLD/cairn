//go:build linux

package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

// connectReady is the byte connect writes once it reached the port: the
// engine tells "connected" from "nothing listens there" before any of the
// program's own bytes arrive.
const connectReady = 0

// connect relays stdin and stdout to a TCP port on the workspace's own
// loopback, for preview links: what a program inside the workspace would
// reach at localhost, whether it listens on 127.0.0.1 or ::1 (Node resolves
// localhost to ::1), and with the workspace's network off.
//
// It is started by `runsc exec`, not as a child of process 1: a relay is a
// passing connection, and the engine closes every one before a full save
// (a restore would kill it anyway).
func connect(port string) int {
	var c net.Conn
	var err error
	for _, host := range []string{"127.0.0.1", "::1"} {
		if c, err = net.DialTimeout("tcp", net.JoinHostPort(host, port), 10*time.Second); err == nil {
			break
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "nothing is listening on port %s: %v\n", port, err)
		return 2
	}
	if _, err := os.Stdout.Write([]byte{connectReady}); err != nil {
		return 1
	}
	go func() {
		_, _ = io.Copy(c, os.Stdin)
		// the engine's side finished sending; the program may still answer
		_ = c.(*net.TCPConn).CloseWrite()
	}()
	_, _ = io.Copy(os.Stdout, c)
	return 0
}
