package rt

import "testing"

func TestAdvancedNormalize(t *testing.T) {
	if a, err := (&Advanced{}).Normalize(); a != nil || err != nil {
		t.Fatalf("empty: %v %v", a, err)
	}
	a, err := (&Advanced{CapAdd: []string{"cap_net_admin", "NET_ADMIN", "sys_time"}, CapDrop: []string{"all"}, GPUs: "all",
		Devices: []string{" /dev/dri "}, ExtraHosts: []string{"db.local:10.0.0.5"}, Ulimits: map[string]Ulimit{"nofile": {1024, 2048}}}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.CapAdd) != 2 || a.CapAdd[0] != "NET_ADMIN" || a.CapDrop[0] != "ALL" || a.GPUs != "nvidia" || a.Devices[0] != "/dev/dri" {
		t.Fatalf("normalised: %+v", a)
	}
	bad := []Advanced{
		{CapAdd: []string{"net admin"}},
		{Devices: []string{"/etc/passwd"}},
		{Devices: []string{"/dev/../etc/shadow"}},
		{Devices: []string{"/dev/sda:/dev/sda:rwx"}},
		{GPUs: "amd"},
		{Sysctls: map[string]string{"kernel.panic": "1"}},
		{HostNetwork: true, Sysctls: map[string]string{"net.ipv4.ip_forward": "1"}},
		{Ulimits: map[string]Ulimit{"files": {1, 1}}},
		{Ulimits: map[string]Ulimit{"nofile": {10, 5}}},
		{ExtraHosts: []string{"db.local=10.0.0.5"}},
		{ExtraHosts: []string{"db.local:not-an-ip"}},
	}
	for i, b := range bad {
		if _, err := b.Normalize(); err == nil {
			t.Errorf("case %d accepted: %+v", i, b)
		}
	}
	if n, u, err := ParseUlimit("nofile=1024:unlimited"); err != nil || n != "nofile" || u.Soft != 1024 || u.Hard != -1 {
		t.Fatalf("ParseUlimit: %s %+v %v", n, u, err)
	}
}
