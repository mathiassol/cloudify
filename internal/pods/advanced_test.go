package pods

import (
	"testing"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func TestCheckAdvanced(t *testing.T) {
	user := &authz.Principal{UserID: "u", Grants: []authz.Grant{{Action: ActManage, Resource: "*"}, {Action: ActCreate, Resource: "*"}}}
	owner := &authz.Principal{UserID: "o", Owner: true}
	priv := &rt.Advanced{Privileged: true}
	if err := CheckAdvanced(user, nil, nil); err != nil {
		t.Fatal("plain pod refused")
	}
	if err := CheckAdvanced(user, nil, priv); err == nil {
		t.Fatal("privileged pod allowed without the permission")
	}
	if err := CheckAdvanced(user, &rt.Advanced{Privileged: true}, priv); err != nil {
		t.Fatal("unchanged options refused on edit")
	}
	if err := CheckAdvanced(user, priv, &rt.Advanced{Privileged: true, HostNetwork: true}); err == nil {
		t.Fatal("changed options allowed without the permission")
	}
	if err := CheckAdvanced(owner, nil, priv); err != nil {
		t.Fatalf("owner refused: %v", err)
	}
	// Removing options needs no permission.
	if err := CheckAdvanced(user, priv, nil); err != nil {
		t.Fatal("removing options refused")
	}
}
