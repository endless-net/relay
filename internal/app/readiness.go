package app

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/endless-net/relay/internal/authz"
)

func (r *Runtime) monitor(a authz.GRPCAuthorizer) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var previous string
	for r.ctx.Err() == nil {
		reason := r.checkDependencies(a)
		r.dependenciesReady.Store(reason == "")
		if reason != previous {
			if reason == "" {
				r.telemetry.log("registry_recovered", "")
			} else {
				r.telemetry.log(reason, "")
			}
			previous = reason
		}
		select {
		case <-r.ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

func (r *Runtime) checkDependencies(a authz.GRPCAuthorizer) string {
	if err := r.db.Ping(r.ctx); err != nil {
		return err.Error()
	}
	if !coordinatorReady(r.ctx, r.httpClient, r.c.Upstream) {
		return "upstream_unavailable"
	}
	bundle, err := a.RelayTrustBundle(r.ctx)
	if err != nil || bundle.Validate() != nil {
		return "trust_unavailable"
	}
	return ""
}

func coordinatorReady(parent context.Context, client *http.Client, origin string) bool {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/readyz", nil)
	if err != nil {
		return false
	}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Cache-Control") != "no-store" {
		return false
	}
	n, err := io.Copy(io.Discard, io.LimitReader(res.Body, 1))
	return err == nil && n == 0
}
