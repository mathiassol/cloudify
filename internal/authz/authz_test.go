package authz

import "testing"

func TestGrantMatch(t *testing.T) {
	cases := []struct {
		g        Grant
		act, res string
		want     bool
	}{
		{Grant{"pods.view", "*"}, "pods.view", "pod:mc", true},
		{Grant{"pods.*", "pod:mc"}, "pods.files.write", "pod:mc", true},
		{Grant{"pods.*", "pod:mc"}, "pods.files.write", "pod:web", false},
		{Grant{"pods.files.read", "pod:*"}, "pods.files.write", "pod:mc", false},
		{Grant{"*", "*"}, "users.manage", "*", true},
		{Grant{"pods.view", "pod:*"}, "pods.view", "pod:x", true},
		{Grant{"pods.view", "pod:*"}, "pods.view", "node:x", false},
		{Grant{"pods.v", "*"}, "pods.view", "*", false},
	}
	for _, c := range cases {
		if got := Match(c.g, c.act, c.res); got != c.want {
			t.Errorf("Match(%v,%s,%s)=%v want %v", c.g, c.act, c.res, got, c.want)
		}
	}
	p := &Principal{Grants: []Grant{{"pods.view", "pod:mc"}}}
	if !p.CanAny("pods.view") || p.CanAny("pods.delete") {
		t.Fatal("CanAny wrong")
	}
	if !(&Principal{Owner: true}).Can("anything", "*") {
		t.Fatal("owner must bypass")
	}
}
