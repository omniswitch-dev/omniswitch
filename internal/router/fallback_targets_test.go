package router

import (
	"context"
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
