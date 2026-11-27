package router

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
)

func TestFallbackTargetsFollowLegacyProvidersInOrder(t *testing.T) {
	registry := provider.NewRegistry()
	for _, name := range []string{"primary", "legacy", "backup"} {
		registry.Register(&fakeProvider{name: name})
	}
	rtr := New(registry)
	route := Route{
		Provider: "primary", Strategy: StrategyRoundRobin, Fallbacks: []string{"legacy"},
		FallbackTargets: []FallbackTarget{
			{Provider: "backup", Model: "backup-model"},
			{Provider: "BACKUP", Model: "backup-model"},
			{Provider: "primary", Model: "another-model"},
		},
	}
	ctx := context.Background()
	request := provider.ChatRequest{Model: "request-model"}
	for _, want := range [][]string{
		{"primary/request-model", "legacy/request-model", "backup/backup-model", "primary/another-model"},
		{"legacy/request-model", "primary/request-model", "backup/backup-model", "primary/another-model"},
	} {
		targets, err := rtr.requestTargets(ctx, request, "", route, true)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for i, target := range targets {
			got = append(got, target.provider.Name()+"/"+target.model)
			if target.fallback != (i > 0) {
				t.Fatalf("target %d fallback = %t", i, target.fallback)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("targets = %v, want %v", got, want)
		}
	}

	ctx = WithProviderAccess(ctx, func(name string) bool { return name == "backup" })
	targets, err := rtr.requestTargets(ctx, request, "", route, true)
	if err != nil || len(targets) != 1 || targets[0].model != "backup-model" || !targets[0].fallback {
		t.Fatalf("allowed fallback = %v, %v", targets, err)
	}
	targets, err = rtr.requestTargets(ctx, request, "backup", route, true)
	if err != nil || len(targets) != 1 || targets[0].model != "request-model" || targets[0].fallback {
		t.Fatalf("explicitly requested provider = %v, %v", targets, err)
	}
}

func TestFallbackHTTPStatusPolicy(t *testing.T) {
	unavailable := &provider.UpstreamError{Op: "primary", StatusCode: http.StatusServiceUnavailable}
	badRequest := &provider.UpstreamError{Op: "primary", StatusCode: http.StatusBadRequest}
	for _, tc := range []struct {
		name     string
		err      error
		codes    []int
		fallback bool
	}{
		{"listed status", unavailable, []int{http.StatusServiceUnavailable}, true},
		{"unlisted status", badRequest, []int{http.StatusServiceUnavailable}, false},
		{"no upstream status", context.DeadlineExceeded, []int{http.StatusGatewayTimeout}, false},
		{"default policy", badRequest, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"chat", "native stream", "synthetic stream"} {
				t.Run(mode, func(t *testing.T) {
					registry := provider.NewRegistry()
					if mode == "native stream" {
						registry.Register(&scriptedStreamer{name: "primary", model: "m", errFirst: tc.err})
					} else {
						registry.Register(&fakeProvider{name: "primary", model: "m", err: tc.err})
					}
					fallbackCalls := 0
					registry.Register(&fakeProvider{name: "backup", model: "backup-model", calls: &fallbackCalls})
					r := New(registry)
					r.SetRoute("m", Route{
						Provider:        "primary",
						FallbackTargets: []FallbackTarget{{Provider: "backup", Model: "backup-model"}},
						FallbackCodes:   tc.codes,
					})
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					req := provider.ChatRequest{Model: "m"}
					var meta provider.ProviderMeta
					var err error
					if mode == "chat" {
						_, meta, err = r.Execute(ctx, req, "")
					} else {
						var chunks <-chan provider.ChatResponseChunk
						chunks, meta, err = r.ExecuteStream(ctx, req, "")
						if err == nil {
							_, streamErr := collect(t, chunks)
							if streamErr != nil {
								t.Fatal(streamErr)
							}
						}
					}
					if tc.fallback {
						if err != nil || fallbackCalls != 1 || !meta.Fallback || meta.Provider != "backup" {
							t.Fatalf("expected fallback success, got calls=%d, meta=%+v, err=%v", fallbackCalls, meta, err)
						}
					} else if !errors.Is(err, tc.err) || fallbackCalls != 0 {
						t.Fatalf("expected original provider error, got fallback calls=%d, err=%v", fallbackCalls, err)
					}
				})
			}
		})
	}
}
