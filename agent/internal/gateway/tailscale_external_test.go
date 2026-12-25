package gateway

import (
	"context"
	"testing"

	"homelab-agent/internal/config"
)

func TestReadTailscaleExternalAggregation(t *testing.T) {
	routers := []config.TailscaleRouter{
		{Name: "node-a", IP: "192.0.2.20", TailscaleIP: "100.64.0.10", Role: "primary"},
		{Name: "node-b", IP: "192.0.2.21", TailscaleIP: "100.64.0.11", Role: "standby"},
	}

	// Both online
	allUp := ReadTailscaleExternal(context.Background(), routers, "192.0.2.0/24", func(_ context.Context, r config.TailscaleRouter) (bool, *float64) {
		ms := 1.2
		return true, &ms
	})
	if !allUp.Online || allUp.Mode != "external" || allUp.DirectPeers != 2 || allUp.IP != "100.64.0.10" || allUp.Subnet != "192.0.2.0/24" {
		t.Fatalf("unexpected allUp: %+v", allUp)
	}

	// Primary down, standby up -> still online with standby IP
	standbyOnly := ReadTailscaleExternal(context.Background(), routers, "192.0.2.0/24", func(_ context.Context, r config.TailscaleRouter) (bool, *float64) {
		if r.Role == "standby" {
			ms := 2.4
			return true, &ms
		}
		return false, nil
	})
	if !standbyOnly.Online || standbyOnly.DirectPeers != 1 || standbyOnly.IP != "100.64.0.11" || standbyOnly.Routers[0].Online || !standbyOnly.Routers[1].Online {
		t.Fatalf("unexpected standbyOnly: %+v", standbyOnly)
	}

	// All down -> offline
	allDown := ReadTailscaleExternal(context.Background(), routers, "192.0.2.0/24", func(context.Context, config.TailscaleRouter) (bool, *float64) {
		return false, nil
	})
	if allDown.Online || allDown.DirectPeers != 0 || allDown.Subnet != "" {
		t.Fatalf("unexpected allDown: %+v", allDown)
	}
}
