package cloudflare

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestCheckAccess(t *testing.T) {
	f := NewFake("tok", "example.dev", "other.net")
	defer f.Close()
	a, err := f.Client().CheckAccess(context.Background())
	if err != nil || a.ZonesErr != nil || a.TunnelsErr != nil || len(a.Zones) != 2 {
		t.Fatalf("full token: %+v %v", a, err)
	}
	f.DenyTunnels = true
	a, _ = f.Client().CheckAccess(context.Background())
	if a.TunnelsErr == nil {
		t.Fatal("missing tunnel permission not detected")
	}
	bad := f.Client()
	bad.Token = "wrong"
	if _, err := bad.CheckAccess(context.Background()); err == nil {
		t.Fatal("invalid token accepted")
	}
}

func TestTokenTemplateURL(t *testing.T) {
	u, err := url.Parse(TokenTemplateURL)
	if err != nil {
		t.Fatal(err)
	}
	var perms []struct{ Key, Type string }
	if err := json.Unmarshal([]byte(u.Query().Get("permissionGroupKeys")), &perms); err != nil {
		t.Fatalf("permissionGroupKeys is not valid JSON: %v", err)
	}
	keys := []string{}
	for _, p := range perms {
		keys = append(keys, p.Key+":"+p.Type)
	}
	if got := strings.Join(keys, ","); got != "zone:read,dns:edit,argotunnel:edit" {
		t.Fatalf("permissions %s", got)
	}
}
