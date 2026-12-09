package pods

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

func TestProjectGrants(t *testing.T) {
	st, err := store.OpenMemory(fmt.Sprintf("pacc%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	m := New()
	c.Register(nodes.New(), m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	_ = m.projects().Put("shop", Project{ID: "shop", Environments: []string{"production", "staging"}})
	_ = m.pods.Put("web", Pod{Name: "web", Project: "shop", Environment: "staging"})
	_ = m.pods.Put("api", Pod{Name: "api", Project: "shop", Environment: "production"})
	_ = m.pods.Put("solo", Pod{Name: "solo"})

	staging := &authz.Principal{Grants: []authz.Grant{{Action: ActManage, Resource: "project:shop/staging"}, {Action: ActCreate, Resource: "project:shop/staging"}}}
	whole := &authz.Principal{Grants: []authz.Grant{{Action: "pods.*", Resource: "project:shop"}}}
	switch {
	case !staging.Can(ActManage, "pod:web"):
		t.Fatal("environment grant does not cover its pod")
	case staging.Can(ActManage, "pod:api"), staging.Can(ActManage, "pod:solo"), staging.Can(ActManage, "*"):
		t.Fatal("environment grant leaks to other pods")
	case !whole.Can(ActDelete, "pod:api") || !whole.Can(ActView, "pod:web") || !whole.Can(ActView, "project:shop/production"):
		t.Fatal("project grant does not cover its environments")
	case whole.Can(ActView, "pod:solo"):
		t.Fatal("project grant leaks outside the project")
	}
	if !CanCreate(staging, "shop", "staging") || CanCreate(staging, "shop", "production") || CanCreate(staging, "", "") || CanCreate(staging, "other", "staging") {
		t.Fatal("create is not limited to the granted environment")
	}
	if !m.projectGranted(staging, Project{ID: "shop", Environments: []string{"production", "staging"}}) || m.projectGranted(staging, Project{ID: "other"}) {
		t.Fatal("project visibility")
	}
}
