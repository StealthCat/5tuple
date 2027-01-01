// Package session connects the alert inbox to the #19 sign-in service and the #21 summary history.
// It is a module of its own so that the inbox never imports the API. The adapters are ready to move
// into the API module when its entry point registers the routes.
package session

import (
	"context"
	"errors"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	inbox "github.com/StealthCat/FlowWatch/features/alerts"
	"github.com/StealthCat/FlowWatch/services/alerts"
	"github.com/StealthCat/FlowWatch/services/summary"
)

// Access answers from the live session. auth.Service.Protect must wrap the routes.
type Access struct{ Auth *auth.Service }

func translate(err error) error {
	switch {
	case errors.Is(err, auth.ErrSignedOut):
		return inbox.ErrSignedOut
	case errors.Is(err, auth.ErrForbidden):
		return inbox.ErrForbidden
	}
	return err
}

func (a Access) Read(ctx context.Context) error {
	return translate(a.Auth.Allowed(ctx, auth.ReadSummary))
}

func (a Access) Manage(ctx context.Context) (string, error) {
	actor, _, err := a.Auth.Principal(ctx)
	if err == nil {
		err = a.Auth.Allowed(ctx, auth.ManageAccounts)
	}
	return actor, translate(err)
}

// FromSummary reads past windows from the local summary history. Its sampling count cannot
// prove that two windows are comparable, so volume rules stay unavailable.
func FromSummary(store *summary.Store) inbox.History {
	return func(ctx context.Context, source string, from, to time.Time) ([]alerts.Window, error) {
		got, err := store.Read(ctx, source, from, to)
		if err != nil {
			return nil, err
		}
		out := make([]alerts.Window, 0, len(got.Windows))
		for _, w := range got.Windows {
			out = append(out, Project(w))
		}
		return out, nil
	}
}

var column = func() map[string]int {
	m := map[string]int{}
	for i, name := range summary.Fields {
		m[name] = i
	}
	return m
}()

// Project keeps only the counters that the rules need.
func Project(w summary.Window) alerts.Window {
	c := func(name string) uint64 { return w.Counts[column[name]] }
	return alerts.Window{End: w.End, Seconds: w.Seconds, Datagrams: c("datagrams"), Rejected: c("rejected"), Invalid: c("invalid"),
		MissingTemplate: c("missing_template"), Records: c("records"), Unreliable: w.Inconsistent()}
}
