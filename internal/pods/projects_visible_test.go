package pods

import (
	"reflect"
	"testing"

	"github.com/mathiassol/cloudify/internal/authz"
)

// A grant on one environment shows that environment and the shared
// variables, not the other environments' variables.
func TestVisibleProject(t *testing.T) {
	p := Project{ID: "shop", Name: "Shop", Environments: []string{"production", "staging"},
		Variables: map[string]map[string]string{"*": {"A": "1"}, "production": {"DB_PASSWORD": "prod"}, "staging": {"DB_PASSWORD": "stage"}}}
	who := func(gs ...authz.Grant) *authz.Principal { return &authz.Principal{UserID: "u", Grants: gs} }
	for _, c := range []struct {
		name string
		pr   *authz.Principal
		pods []View
		envs []string
		vars []string
	}{
		{"owner", &authz.Principal{Owner: true}, nil, []string{"production", "staging"}, []string{"*", "production", "staging"}},
		{"project grant", who(authz.Grant{Action: "pods.logs", Resource: "project:shop"}), nil, []string{"production", "staging"}, []string{"*", "production", "staging"}},
		{"global view", who(authz.Grant{Action: "pods.view", Resource: "*"}), nil, []string{"production", "staging"}, []string{"*", "production", "staging"}},
		{"staging only", who(authz.Grant{Action: "pods.manage", Resource: "project:shop/staging"}), nil, []string{"staging"}, []string{"*", "staging"}},
		{"a pod in production", who(authz.Grant{Action: "pods.view", Resource: "pod:web"}), []View{{Pod: Pod{Name: "web", Project: "shop", Environment: "production"}}},
			[]string{"production"}, []string{"*", "production"}},
		{"nothing", who(), nil, []string{}, []string{}},
	} {
		got := visibleProject(c.pr, p, c.pods)
		var vars []string
		for _, k := range []string{"*", "production", "staging"} {
			if _, ok := got.Variables[k]; ok {
				vars = append(vars, k)
			}
		}
		if vars == nil {
			vars = []string{}
		}
		if !reflect.DeepEqual(got.Environments, c.envs) || !reflect.DeepEqual(vars, c.vars) {
			t.Errorf("%s: environments %v variables %v", c.name, got.Environments, vars)
		}
	}
	if p.Variables["staging"]["DB_PASSWORD"] != "stage" || len(p.Environments) != 2 {
		t.Fatal("the stored project was changed")
	}
}
