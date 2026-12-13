package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestTunPreparationOrderingAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		matched      bool
		fail, cancel string
		want         []string
	}{
		{"matching installed", true, "", "", []string{"preflight", "installed", "revalidate", "connect"}},
		{"prepare then connect", false, "", "", []string{"preflight", "installed", "authenticate", "install", "revalidate", "connect"}},
		{"invalid config", false, "preflight", "", []string{"preflight"}},
		{"untrusted source", false, "authenticate", "", []string{"preflight", "installed", "authenticate"}},
		{"failed transaction", false, "install", "", []string{"preflight", "installed", "authenticate", "install"}},
		{"invalid installed result", false, "revalidate", "", []string{"preflight", "installed", "authenticate", "install", "revalidate"}},
		{"cancel before UAC", false, "", "authenticate", []string{"preflight", "installed", "authenticate"}},
		{"cancel while installation finishes", false, "", "install", []string{"preflight", "installed", "authenticate", "install"}},
		{"cancel before connect", false, "", "revalidate", []string{"preflight", "installed", "authenticate", "install", "revalidate"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls []string
			hook := func(name string) func(context.Context) error {
				return func(context.Context) error {
					calls = append(calls, name)
					if tc.cancel == name {
						cancel()
					}
					if tc.fail == name {
						return errors.New("synthetic failure")
					}
					return nil
				}
			}
			p := tunPreparation{preflight: hook("preflight"), installed: func(context.Context) (bool, error) { calls = append(calls, "installed"); return tc.matched, nil }, authenticate: hook("authenticate"), install: hook("install"), revalidate: hook("revalidate"), connect: hook("connect")}
			err := p.run(ctx)
			if (err == nil) != (tc.fail == "" && tc.cancel == "") || !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("calls=%v err=%v", calls, err)
			}
			if tc.cancel != "" && !errors.Is(err, errConnectionCancelled) {
				t.Fatal("cancellation must dominate late success")
			}
		})
	}
}

func TestTunPreparationNoImplicitInstaller(t *testing.T) {
	calls := 0
	p := tunPreparation{preflight: func(context.Context) error { return nil }, installed: func(context.Context) (bool, error) { return false, nil }, install: func(context.Context) error { calls++; return nil }, connect: func(context.Context) error { calls++; return nil }}
	if !errors.Is(p.run(context.Background()), errTunReleaseTrust) || calls != 0 {
		t.Fatal("missing trust must not request elevation or connection")
	}
}
