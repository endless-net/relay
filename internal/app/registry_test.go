package app

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRegistryGateDoesNotInvokeMutationWhileUnavailable(t *testing.T) {
	r := &Runtime{}
	calls := 0
	handler := func(context.Context, any) (any, error) {
		calls++
		return nil, nil
	}
	for _, available := range []bool{false, true, false} {
		r.dependenciesReady.Store(available)
		_, err := r.requireDependencies(t.Context(), nil, nil, handler)
		if available && err != nil || !available && status.Code(err) != codes.Unavailable {
			t.Fatalf("registry available=%v: %v", available, err)
		}
	}
	if calls != 1 {
		t.Fatalf("handler invoked %d times", calls)
	}
}

type probeResponse struct {
	code        int
	cache, body string
}

func (p probeResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != "GET" || req.URL.String() != "https://coordinator:8443/readyz" || req.Header.Get("Authorization") != "" {
		return nil, io.ErrUnexpectedEOF
	}
	if _, ok := req.Context().Deadline(); !ok {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: p.code, Header: http.Header{"Cache-Control": {p.cache}}, Body: io.NopCloser(strings.NewReader(p.body))}, nil
}

func TestUpstreamReadinessContract(t *testing.T) {
	for i, response := range []probeResponse{{204, "no-store", ""}, {200, "no-store", ""}, {204, "", ""}, {204, "no-store", "data"}, {503, "no-store", ""}, {302, "no-store", ""}} {
		if coordinatorReady(t.Context(), &http.Client{Transport: response}, "https://coordinator:8443") != (i == 0) {
			t.Fatal(response)
		}
	}
}
