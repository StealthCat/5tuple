package main

import (
	"errors"
	"net/http"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	"github.com/StealthCat/FlowWatch/api/read"
	contract "github.com/StealthCat/FlowWatch/contracts/api"
	savedviews "github.com/StealthCat/FlowWatch/features/saved-views"
)

// The service has one detail source and its retention is fixed until restart.
// Request callbacks run only after run has installed cfg.Auth.
func registerViews(cfg *read.Config, local *auth.Config, retention time.Duration) (func(), error) {
	api, err := contract.Load(cfg.Contracts)
	op := api["queryFlows"]
	if err != nil || op == nil || op.Permission != string(auth.ReadDetail) {
		return nil, errors.New("cannot initialize saved view validation")
	}
	views := savedviews.New(func(r *http.Request) savedviews.Grant {
		id, _, err := cfg.Auth.Principal(r.Context())
		if err == nil {
			err = cfg.Auth.Allowed(r.Context(), auth.ReadDetail)
		}
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrSignedOut):
				return savedviews.Grant{Denied: http.StatusUnauthorized}
			case errors.Is(err, auth.ErrForbidden):
				return savedviews.Grant{Denied: http.StatusForbidden}
			default:
				return savedviews.Grant{Denied: http.StatusServiceUnavailable}
			}
		}
		return savedviews.Grant{Owner: id, ReadDetail: true, Retention: retention, Until: time.Now().Add(retention)}
	}, op.CheckRequest, nil)
	local.RevokePrivate = views.Revoke
	cfg.Routes = append(cfg.Routes, func(mux *http.ServeMux) {
		mux.Handle("POST /api/saved-views", cfg.Auth.Require(auth.ReadDetail, views))
	})

	// Every access checks expiry too, even between idle cleanup passes.
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				views.Purge()
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); <-stopped }, nil
}
