package engine

import (
	"context"
	"fmt"
	"strings"
)

// A workspace belongs to one of the company's users (Workspace.User), named
// by the company's own ID for them, and carries the app's labels. Who may
// say which user a workspace is for:
//   - a key bound to a user (an own key created with one) makes workspaces
//     for that user only, whatever it asks for;
//   - an own key bound to no user cannot name one;
//   - any other key (the company's app, an admin) names any user.

const (
	maxUserLen   = 256
	maxLabels    = 32
	maxLabelKey  = 63
	maxLabelText = 256
)

func validUser(user string) error {
	if len(user) > maxUserLen || strings.TrimSpace(user) != user || strings.ContainsFunc(user, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("%w: user %q: at most %d characters, no spaces at either end, no control characters", ErrInvalid, user, maxUserLen)
	}
	return nil
}

func validLabels(labels map[string]string) error {
	if len(labels) > maxLabels {
		return fmt.Errorf("%w: at most %d labels", ErrInvalid, maxLabels)
	}
	for k, v := range labels {
		if k == "" || len(k) > maxLabelKey || strings.Trim(k, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-") != "" {
			return fmt.Errorf("%w: label %q: up to %d letters, digits and . _ / -", ErrInvalid, k, maxLabelKey)
		}
		if len(v) > maxLabelText || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return fmt.Errorf("%w: label %s: a value of at most %d characters, no control characters", ErrInvalid, k, maxLabelText)
		}
	}
	return nil
}

// decideUser settles which user a new workspace is for, from who asks.
func (e *Engine) decideUser(ctx context.Context, req *CreateRequest) error {
	if err := validLabels(req.Labels); err != nil {
		return err
	}
	c, _ := CallerOf(ctx)
	switch {
	case c.User != "":
		if req.User != "" && req.User != c.User {
			return fmt.Errorf("%w: this key acts for user %q only", ErrInvalid, c.User)
		}
		req.User = c.User
	case c.Own && req.User != "":
		return fmt.Errorf("%w: this key acts for no user; a key created with one, or the app's key, names the user", ErrInvalid)
	}
	if req.User != "" {
		return validUser(req.User)
	}
	return nil
}
