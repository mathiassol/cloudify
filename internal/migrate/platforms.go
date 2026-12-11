package migrate

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/builds"
	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Platforms Cloudify imports from.
const (
	PlatformCoolify   = "coolify"
	PlatformDokploy   = "dokploy"
	PlatformCapRover  = "caprover"
	PlatformPortainer = "portainer"
)

// PlatformApp is one thing on another platform and what it becomes here.
type PlatformApp struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Kind        string            `json:"kind"` // compose | image | git | database
	Project     string            `json:"project"`
	Environment string            `json:"environment"`
	Compose     string            `json:"compose,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Spec        *pods.Spec        `json:"spec,omitempty"` // image and database
	Repo        *RepoPlan         `json:"repo,omitempty"` // git
	Domains     []Domain          `json:"domains,omitempty"`
	// Clean is true when everything maps; Notes say what does not.
	Clean bool     `json:"clean"`
	Notes []string `json:"notes"`
}

// RepoPlan is a Git deploy.
type RepoPlan struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
	Kind   string `json:"kind"` // dockerfile | compose | railpack | auto
	Path   string `json:"path,omitempty"`
	Port   int    `json:"port,omitempty"`
}

// Domain is a public address of an app.
type Domain struct {
	Host string `json:"host"`
	Port int    `json:"port,omitempty"`
	Pod  string `json:"pod,omitempty"` // for compose: which service
}

type platformInput struct {
	Platform string `json:"platform"`
	URL      string `json:"url"`
	Token    string `json:"token"` // API key, token or (CapRover) password
	// Import: which apps (ids), and whether to publish their domains.
	Apps    []string `json:"apps"`
	Domains bool     `json:"domains"`
	Node    string   `json:"node"`
}

type platformClient struct {
	base, token string
	http        *http.Client
	header      string // the auth header
	prefix      string // the header value prefix ("Bearer ")
}

func (c *platformClient) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	if c.header != "" {
		req.Header.Set(c.header, c.prefix+c.token)
	}
	req.Header.Set("Accept", "application/json")
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode >= 300 {
		return answerError(method+" "+path, resp.StatusCode, b)
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (m *Module) platformScan(ctx context.Context, in platformInput) ([]PlatformApp, error) {
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, api.BadRequest("enter the platform's address, e.g. https://coolify.example.com")
	}
	c := &platformClient{base: strings.TrimRight(in.URL, "/"), token: in.Token, http: m.HTTP}
	var apps []PlatformApp
	switch in.Platform {
	case PlatformCoolify:
		c.header, c.prefix = "Authorization", "Bearer "
		apps, err = scanCoolify(ctx, c)
	case PlatformDokploy:
		c.header = "x-api-key"
		apps, err = scanDokploy(ctx, c)
	case PlatformCapRover:
		apps, err = scanCapRover(ctx, c)
	case PlatformPortainer:
		c.header = "X-API-Key"
		apps, err = scanPortainer(ctx, c)
	default:
		return nil, api.BadRequest("platform must be coolify, dokploy, caprover or portainer")
	}
	if err != nil {
		return nil, api.E(http.StatusBadGateway, "platform_error", "%v", err)
	}
	for i := range apps {
		a := &apps[i]
		a.Project, a.Environment = podName(a.Project), podName(a.Environment)
		if a.Environment == "" || a.Environment == "server" {
			a.Environment = pods.DefaultEnvironment
		}
		if a.Notes == nil {
			a.Notes = []string{}
		}
		if a.Spec != nil {
			a.Spec.Project, a.Spec.Environment = a.Project, a.Environment
		}
		if a.Kind != "git" {
			a.Notes = append(a.Notes, "its data stays on the old server: copy volumes with Docker adoption on that server, or restore a backup")
		}
		a.Clean = len(a.Notes) <= 1
	}
	sort.Slice(apps, func(i, j int) bool {
		if apps[i].Project != apps[j].Project {
			return apps[i].Project < apps[j].Project
		}
		return apps[i].Name < apps[j].Name
	})
	return apps, nil
}

// ---- Coolify (v4 API: /api/v1, a Bearer token) ----

func scanCoolify(ctx context.Context, c *platformClient) ([]PlatformApp, error) {
	// Projects and environments by id, for names.
	var resources []map[string]any
	if err := c.do(ctx, "GET", "/api/v1/resources", nil, &resources); err != nil {
		return nil, err
	}
	var out []PlatformApp
	envOf := func(kind, uuid string) map[string]string {
		var envs []struct {
			Key       string `json:"key"`
			Value     string `json:"value"`
			RealValue string `json:"real_value"`
			IsPreview bool   `json:"is_preview"`
		}
		_ = c.do(ctx, "GET", "/api/v1/"+kind+"/"+uuid+"/envs", nil, &envs)
		m := map[string]string{}
		for _, e := range envs {
			if e.IsPreview {
				continue
			}
			v := e.RealValue
			if v == "" {
				v = e.Value
			}
			m[e.Key] = v
		}
		return m
	}
	for _, r := range resources {
		uuid, _ := r["uuid"].(string)
		name, _ := r["name"].(string)
		typ, _ := r["type"].(string)
		project, env := coolifyPlace(r)
		a := PlatformApp{ID: uuid, Name: podName(name), Project: project, Environment: env}
		for _, d := range strings.Split(str(r["fqdn"]), ",") {
			if h := hostOf(d); h != "" {
				a.Domains = append(a.Domains, Domain{Host: h})
			}
		}
		switch {
		case typ == "application":
			var app map[string]any
			if err := c.do(ctx, "GET", "/api/v1/applications/"+uuid, nil, &app); err == nil {
				r = app
			}
			port, _ := strconv.Atoi(strings.Split(str(r["ports_exposes"]), ",")[0])
			for i := range a.Domains {
				a.Domains[i].Port = port
			}
			switch str(r["build_pack"]) {
			case "dockerimage":
				a.Kind = "image"
				image := str(r["docker_registry_image_name"])
				if tag := str(r["docker_registry_image_tag"]); tag != "" {
					image += ":" + tag
				}
				a.Spec = &pods.Spec{Name: a.Name, Image: image, Env: envOf("applications", uuid), Restart: pods.RestartAlways}
				if port > 0 {
					a.Spec.Ports = []rt.Port{{Port: port, Protocol: "tcp"}}
				}
			case "dockercompose":
				a.Kind, a.Compose, a.Env = "compose", decodeMaybeB64(str(r["docker_compose_raw"])), envOf("applications", uuid)
				if a.Compose == "" {
					a.Kind = "git"
					a.Repo = &RepoPlan{URL: gitURL(str(r["git_repository"])), Branch: str(r["git_branch"]), Kind: "compose", Path: strings.TrimPrefix(str(r["docker_compose_location"]), "/")}
				}
			default: // nixpacks, dockerfile, static
				a.Kind = "git"
				kind := "railpack"
				if str(r["build_pack"]) == "dockerfile" {
					kind = "dockerfile"
				}
				a.Repo = &RepoPlan{URL: gitURL(str(r["git_repository"])), Branch: str(r["git_branch"]), Kind: kind, Port: port,
					Path: strings.TrimPrefix(str(r["dockerfile_location"]), "/")}
				a.Env = envOf("applications", uuid)
				if str(r["build_pack"]) == "nixpacks" {
					a.Notes = append(a.Notes, "built with Nixpacks there: Cloudify builds it with Railpack, which detects the same languages")
				}
				if str(r["build_pack"]) == "static" {
					a.Notes = append(a.Notes, "a static site: Railpack serves it after building")
				}
			}
		case typ == "service":
			var svc map[string]any
			if err := c.do(ctx, "GET", "/api/v1/services/"+uuid, nil, &svc); err == nil {
				r = svc
			}
			a.Kind, a.Compose, a.Env = "compose", decodeMaybeB64(str(r["docker_compose_raw"])), envOf("services", uuid)
			a.Notes = append(a.Notes, "a one-click service: its SERVICE_* magic variables are filled from the saved values")
		case strings.HasPrefix(typ, "standalone-"):
			a.Kind = "database"
			a.Spec = coolifyDatabase(typ, r, a.Name)
			if a.Spec == nil {
				a.Kind = "unsupported"
				a.Notes = append(a.Notes, "this database type is not imported yet")
			}
		default:
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

func coolifyPlace(r map[string]any) (project, env string) {
	if e, ok := r["environment"].(map[string]any); ok {
		env = str(e["name"])
		if p, ok := e["project"].(map[string]any); ok {
			project = str(p["name"])
		}
	}
	if project == "" {
		project = "coolify"
	}
	return project, env
}

func coolifyDatabase(typ string, r map[string]any, name string) *pods.Spec {
	image := str(r["image"])
	vol := func(path string) []rt.Volume { return []rt.Volume{{Name: "data", Path: path}} }
	s := &pods.Spec{Name: name, Image: image, Restart: pods.RestartAlways, Env: map[string]string{}}
	switch typ {
	case "standalone-postgresql":
		s.Env = map[string]string{"POSTGRES_USER": str(r["postgres_user"]), "POSTGRES_PASSWORD": str(r["postgres_password"]), "POSTGRES_DB": str(r["postgres_db"])}
		s.Volumes, s.Ports = vol("/var/lib/postgresql/data"), []rt.Port{{Port: 5432}}
	case "standalone-mysql":
		s.Env = map[string]string{"MYSQL_ROOT_PASSWORD": str(r["mysql_root_password"]), "MYSQL_USER": str(r["mysql_user"]), "MYSQL_PASSWORD": str(r["mysql_password"]), "MYSQL_DATABASE": str(r["mysql_database"])}
		s.Volumes, s.Ports = vol("/var/lib/mysql"), []rt.Port{{Port: 3306}}
	case "standalone-mariadb":
		s.Env = map[string]string{"MARIADB_ROOT_PASSWORD": str(r["mariadb_root_password"]), "MARIADB_USER": str(r["mariadb_user"]), "MARIADB_PASSWORD": str(r["mariadb_password"]), "MARIADB_DATABASE": str(r["mariadb_database"])}
		s.Volumes, s.Ports = vol("/var/lib/mysql"), []rt.Port{{Port: 3306}}
	case "standalone-redis":
		s.Env = map[string]string{"REDIS_PASSWORD": str(r["redis_password"])}
		s.Volumes, s.Ports = vol("/data"), []rt.Port{{Port: 6379}}
		if pw := str(r["redis_password"]); pw != "" {
			s.Args = []string{"redis-server", "--requirepass", pw}
		}
	case "standalone-mongodb":
		s.Env = map[string]string{"MONGO_INITDB_ROOT_USERNAME": str(r["mongo_initdb_root_username"]), "MONGO_INITDB_ROOT_PASSWORD": str(r["mongo_initdb_root_password"])}
		s.Volumes, s.Ports = vol("/data/db"), []rt.Port{{Port: 27017}}
	default:
		return nil
	}
	for k, v := range s.Env {
		if v == "" {
			delete(s.Env, k)
		}
	}
	if s.Image == "" {
		return nil
	}
	return s
}

// ---- Dokploy (/api/<router>.<procedure>, x-api-key) ----

func scanDokploy(ctx context.Context, c *platformClient) ([]PlatformApp, error) {
	var projects []struct {
		Name         string `json:"name"`
		Environments []struct {
			Name         string `json:"name"`
			Applications []struct {
				ApplicationID string `json:"applicationId"`
			} `json:"applications"`
			Compose []struct {
				ComposeID string `json:"composeId"`
			} `json:"compose"`
			Postgres []struct {
				PostgresID string `json:"postgresId"`
			} `json:"postgres"`
			MySQL []struct {
				MySQLID string `json:"mysqlId"`
			} `json:"mysql"`
			MariaDB []struct {
				MariaDBID string `json:"mariadbId"`
			} `json:"mariadb"`
			Redis []struct {
				RedisID string `json:"redisId"`
			} `json:"redis"`
			Mongo []struct {
				MongoID string `json:"mongoId"`
			} `json:"mongo"`
		} `json:"environments"`
	}
	if err := c.do(ctx, "GET", "/api/project.all", nil, &projects); err != nil {
		return nil, err
	}
	var out []PlatformApp
	for _, p := range projects {
		for _, e := range p.Environments {
			for _, a := range e.Applications {
				var app map[string]any
				if err := c.do(ctx, "GET", "/api/application.one?applicationId="+url.QueryEscape(a.ApplicationID), nil, &app); err != nil {
					return nil, err
				}
				out = append(out, dokployApp(app, p.Name, e.Name))
			}
			for _, cmp := range e.Compose {
				var cm map[string]any
				if err := c.do(ctx, "GET", "/api/compose.one?composeId="+url.QueryEscape(cmp.ComposeID), nil, &cm); err != nil {
					return nil, err
				}
				pa := PlatformApp{ID: "compose:" + cmp.ComposeID, Name: podName(str(cm["name"])), Project: p.Name, Environment: e.Name,
					Kind: "compose", Compose: str(cm["composeFile"]), Env: parseEnvBlock(str(cm["env"]))}
				if pa.Compose == "" || str(cm["sourceType"]) != "raw" {
					pa.Kind = "git"
					pa.Repo = &RepoPlan{URL: gitURL(firstNonEmpty(str(cm["customGitUrl"]), dokployRepo(cm))), Branch: firstNonEmpty(str(cm["customGitBranch"]), str(cm["branch"])),
						Kind: "compose", Path: strings.TrimPrefix(str(cm["composePath"]), "./")}
				}
				pa.Domains = dokployDomains(cm)
				out = append(out, pa)
			}
			dbs := []struct {
				kind string
				ids  []string
			}{{"postgres", nil}, {"mysql", nil}, {"mariadb", nil}, {"redis", nil}, {"mongo", nil}}
			for _, x := range e.Postgres {
				dbs[0].ids = append(dbs[0].ids, x.PostgresID)
			}
			for _, x := range e.MySQL {
				dbs[1].ids = append(dbs[1].ids, x.MySQLID)
			}
			for _, x := range e.MariaDB {
				dbs[2].ids = append(dbs[2].ids, x.MariaDBID)
			}
			for _, x := range e.Redis {
				dbs[3].ids = append(dbs[3].ids, x.RedisID)
			}
			for _, x := range e.Mongo {
				dbs[4].ids = append(dbs[4].ids, x.MongoID)
			}
			for _, db := range dbs {
				for _, id := range db.ids {
					var d map[string]any
					if err := c.do(ctx, "GET", "/api/"+db.kind+".one?"+db.kind+"Id="+url.QueryEscape(id), nil, &d); err != nil {
						return nil, err
					}
					out = append(out, dokployDatabase(db.kind, id, d, p.Name, e.Name))
				}
			}
		}
	}
	return out, nil
}

func dokployApp(app map[string]any, project, env string) PlatformApp {
	a := PlatformApp{ID: "app:" + str(app["applicationId"]), Name: podName(str(app["name"])), Project: project, Environment: env, Env: parseEnvBlock(str(app["env"]))}
	a.Domains = dokployDomains(app)
	port := 0
	if ps, ok := app["ports"].([]any); ok && len(ps) > 0 {
		if p, ok := ps[0].(map[string]any); ok {
			port = int(num(p["targetPort"]))
		}
	}
	if port == 0 && len(a.Domains) > 0 {
		port = a.Domains[0].Port
	}
	switch str(app["sourceType"]) {
	case "docker":
		a.Kind = "image"
		a.Spec = &pods.Spec{Name: a.Name, Image: str(app["dockerImage"]), Env: a.Env, Restart: pods.RestartAlways}
		if port > 0 {
			a.Spec.Ports = []rt.Port{{Port: port}}
		}
		for _, mt := range anyList(app["mounts"]) {
			mm, _ := mt.(map[string]any)
			if str(mm["type"]) == "volume" {
				a.Spec.Volumes = append(a.Spec.Volumes, rt.Volume{Name: volName(str(mm["volumeName"])), Path: str(mm["mountPath"])})
			} else {
				a.Notes = append(a.Notes, "mount "+str(mm["mountPath"])+" ("+str(mm["type"])+") is not imported")
			}
		}
	case "drop":
		a.Kind = "unsupported"
		a.Notes = append(a.Notes, "deployed from an uploaded archive: connect its code from Git instead")
	default:
		a.Kind = "git"
		kind := "railpack"
		if str(app["buildType"]) == "dockerfile" {
			kind = "dockerfile"
		}
		if bt := str(app["buildType"]); bt != "" && bt != "dockerfile" && bt != "railpack" && bt != "nixpacks" {
			a.Notes = append(a.Notes, "built with "+bt+" there: Cloudify uses Railpack")
		}
		a.Repo = &RepoPlan{URL: gitURL(firstNonEmpty(str(app["customGitUrl"]), dokployRepo(app))), Branch: firstNonEmpty(str(app["customGitBranch"]), str(app["branch"])),
			Kind: kind, Port: port, Path: strings.TrimPrefix(str(app["dockerfile"]), "./")}
	}
	for i := range a.Domains {
		if a.Domains[i].Port == 0 {
			a.Domains[i].Port = port
		}
	}
	return a
}

func dokployRepo(m map[string]any) string {
	owner, repo := str(m["owner"]), str(m["repository"])
	if owner == "" || repo == "" {
		return ""
	}
	return "https://github.com/" + owner + "/" + repo
}

func dokployDomains(m map[string]any) []Domain {
	var out []Domain
	for _, d := range anyList(m["domains"]) {
		dm, _ := d.(map[string]any)
		if h := str(dm["host"]); h != "" {
			out = append(out, Domain{Host: h, Port: int(num(dm["port"])), Pod: podName(str(dm["serviceName"]))})
		}
	}
	return out
}

func dokployDatabase(kind, id string, d map[string]any, project, env string) PlatformApp {
	a := PlatformApp{ID: kind + ":" + id, Name: podName(str(d["name"])), Kind: "database", Project: project, Environment: env}
	image := str(d["dockerImage"])
	s := &pods.Spec{Name: a.Name, Image: image, Restart: pods.RestartAlways, Env: parseEnvBlock(str(d["env"]))}
	set := func(k, v string) {
		if v != "" {
			s.Env[k] = v
		}
	}
	switch kind {
	case "postgres":
		set("POSTGRES_USER", str(d["databaseUser"]))
		set("POSTGRES_PASSWORD", str(d["databasePassword"]))
		set("POSTGRES_DB", str(d["databaseName"]))
		s.Volumes, s.Ports = []rt.Volume{{Name: "data", Path: "/var/lib/postgresql/data"}}, []rt.Port{{Port: 5432}}
	case "mysql", "mariadb":
		p := "MYSQL"
		if kind == "mariadb" {
			p = "MARIADB"
		}
		set(p+"_ROOT_PASSWORD", str(d["databaseRootPassword"]))
		set(p+"_USER", str(d["databaseUser"]))
		set(p+"_PASSWORD", str(d["databasePassword"]))
		set(p+"_DATABASE", str(d["databaseName"]))
		s.Volumes, s.Ports = []rt.Volume{{Name: "data", Path: "/var/lib/mysql"}}, []rt.Port{{Port: 3306}}
	case "redis":
		if pw := str(d["databasePassword"]); pw != "" {
			s.Args = []string{"redis-server", "--requirepass", pw}
		}
		s.Volumes, s.Ports = []rt.Volume{{Name: "data", Path: "/data"}}, []rt.Port{{Port: 6379}}
	case "mongo":
		set("MONGO_INITDB_ROOT_USERNAME", str(d["databaseUser"]))
		set("MONGO_INITDB_ROOT_PASSWORD", str(d["databasePassword"]))
		s.Volumes, s.Ports = []rt.Volume{{Name: "data", Path: "/data/db"}}, []rt.Port{{Port: 27017}}
	}
	if image == "" {
		a.Kind = "unsupported"
		a.Notes = append(a.Notes, "no image recorded for this database")
	}
	a.Spec = s
	return a
}

// ---- CapRover (/api/v2, a password exchanged for a token) ----

func scanCapRover(ctx context.Context, c *platformClient) ([]PlatformApp, error) {
	var login struct {
		Status int `json:"status"`
		Data   struct {
			Token string `json:"token"`
		} `json:"data"`
		Description string `json:"description"`
	}
	if err := c.do(ctx, "POST", "/api/v2/login", map[string]string{"password": c.token}, &login); err != nil {
		return nil, err
	}
	if login.Data.Token == "" {
		return nil, fmt.Errorf("CapRover refused the password: %s", login.Description)
	}
	c.header, c.prefix, c.token = "x-captain-auth", "", login.Data.Token
	var defs struct {
		Data struct {
			RootDomain     string `json:"rootDomain"`
			AppDefinitions []struct {
				AppName        string `json:"appName"`
				InstanceCount  int    `json:"instanceCount"`
				ContainerHTTP  int    `json:"containerHttpPort"`
				NotExposeAsWeb bool   `json:"notExposeAsWebApp"`
				DeployedVer    int    `json:"deployedVersion"`
				Versions       []struct {
					Version           int    `json:"version"`
					DeployedImageName string `json:"deployedImageName"`
				} `json:"versions"`
				EnvVars []struct{ Key, Value string } `json:"envVars"`
				Volumes []struct {
					ContainerPath string `json:"containerPath"`
					VolumeName    string `json:"volumeName"`
					HostPath      string `json:"hostPath"`
				} `json:"volumes"`
				Ports []struct {
					ContainerPort int `json:"containerPort"`
					HostPort      int `json:"hostPort"`
				} `json:"ports"`
				CustomDomain []struct {
					PublicDomain string `json:"publicDomain"`
				} `json:"customDomain"`
			} `json:"appDefinitions"`
		} `json:"data"`
	}
	if err := c.do(ctx, "GET", "/api/v2/user/apps/appDefinitions", nil, &defs); err != nil {
		return nil, err
	}
	var out []PlatformApp
	for _, d := range defs.Data.AppDefinitions {
		a := PlatformApp{ID: d.AppName, Name: podName(d.AppName), Kind: "image", Project: "caprover", Notes: []string{}}
		image := ""
		for _, v := range d.Versions {
			if v.Version == d.DeployedVer {
				image = v.DeployedImageName
			}
		}
		s := &pods.Spec{Name: a.Name, Image: image, Restart: pods.RestartAlways, Env: map[string]string{}}
		for _, e := range d.EnvVars {
			s.Env[e.Key] = e.Value
		}
		port := d.ContainerHTTP
		if port == 0 {
			port = 80
		}
		if !d.NotExposeAsWeb {
			s.Ports = append(s.Ports, rt.Port{Port: port})
			for _, cd := range d.CustomDomain {
				a.Domains = append(a.Domains, Domain{Host: cd.PublicDomain, Port: port})
			}
		}
		for _, p := range d.Ports {
			s.Ports = append(s.Ports, rt.Port{Port: p.ContainerPort})
			a.Notes = append(a.Notes, fmt.Sprintf("port %d was published on %d: add a TCP endpoint for it", p.ContainerPort, p.HostPort))
		}
		for _, v := range d.Volumes {
			if v.HostPath != "" {
				a.Notes = append(a.Notes, "folder "+v.HostPath+" on the server is not imported")
				continue
			}
			s.Volumes = append(s.Volumes, rt.Volume{Name: volName(v.VolumeName), Path: v.ContainerPath})
		}
		if d.InstanceCount > 1 {
			s.Replicas = d.InstanceCount
		}
		if strings.Contains(image, "img-captain-") || strings.HasPrefix(image, "captain-") {
			a.Notes = append(a.Notes, "the image was built on CapRover and lives in its registry: add that registry, or deploy the code from Git")
		}
		if image == "" {
			a.Kind = "unsupported"
			a.Notes = append(a.Notes, "never deployed")
		}
		a.Spec = s
		out = append(out, a)
	}
	return out, nil
}

// ---- Portainer (/api, an access token in X-API-Key) ----

func scanPortainer(ctx context.Context, c *platformClient) ([]PlatformApp, error) {
	var stacks []struct {
		ID         int    `json:"Id"`
		Name       string `json:"Name"`
		Type       int    `json:"Type"` // 1 swarm, 2 compose, 3 kubernetes
		EndpointID int    `json:"EndpointId"`
		Env        []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"Env"`
		GitConfig *struct {
			URL            string `json:"URL"`
			ReferenceName  string `json:"ReferenceName"`
			ConfigFilePath string `json:"ConfigFilePath"`
		} `json:"GitConfig"`
	}
	if err := c.do(ctx, "GET", "/api/stacks", nil, &stacks); err != nil {
		return nil, err
	}
	var out []PlatformApp
	for _, s := range stacks {
		a := PlatformApp{ID: strconv.Itoa(s.ID), Name: podName(s.Name), Project: s.Name, Kind: "compose", Env: map[string]string{}, Notes: []string{}}
		for _, e := range s.Env {
			a.Env[e.Name] = e.Value
		}
		switch s.Type {
		case 3:
			a.Kind = "unsupported"
			a.Notes = append(a.Notes, "a Kubernetes stack: not imported")
		default:
			var f struct {
				StackFileContent string `json:"StackFileContent"`
			}
			if err := c.do(ctx, "GET", fmt.Sprintf("/api/stacks/%d/file", s.ID), nil, &f); err != nil {
				return nil, err
			}
			a.Compose = f.StackFileContent
			if s.Type == 1 {
				a.Notes = append(a.Notes, "a Swarm stack: deploy.placement and swarm-only options are ignored")
			}
			if s.GitConfig != nil && s.GitConfig.URL != "" {
				a.Notes = append(a.Notes, "deployed from Git there ("+s.GitConfig.URL+"): connect the repository with --kind compose to keep that")
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// ---- import ----

func (m *Module) handlePlatformScan(w http.ResponseWriter, r *http.Request) error {
	var in platformInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	apps, err := m.platformScan(r.Context(), in)
	if err != nil {
		return err
	}
	if apps == nil {
		apps = []PlatformApp{}
	}
	api.OK(w, map[string]any{"apps": apps})
	return nil
}

// PlatformResult is what one app became.
type PlatformResult struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Did   string `json:"did,omitempty"`
	Error string `json:"error,omitempty"`
}

func (m *Module) handlePlatformImport(w http.ResponseWriter, r *http.Request) error {
	var in platformInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	apps, err := m.platformScan(r.Context(), in)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, id := range in.Apps {
		want[id] = true
	}
	pr := authz.From(r.Context())
	results := []PlatformResult{}
	for _, a := range apps {
		if !want[a.ID] {
			continue
		}
		res := PlatformResult{ID: a.ID, Name: a.Name}
		did, err := m.importApp(r.Context(), pr, a, in)
		if err != nil {
			res.Error = err.Error()
		} else {
			res.OK, res.Did = true, did
		}
		results = append(results, res)
	}
	if len(results) == 0 {
		return api.BadRequest("choose the apps to import")
	}
	m.c.Audit(r, "migrate.platform", in.Platform, map[string]any{"url": in.URL, "apps": len(results)})
	api.OK(w, map[string]any{"results": results})
	return nil
}

func (m *Module) importApp(ctx context.Context, pr *authz.Principal, a PlatformApp, in platformInput) (string, error) {
	if !pods.CanCreate(pr, a.Project, a.Environment) {
		return "", api.ErrForbidden
	}
	switch a.Kind {
	case "compose":
		if m.compose == nil {
			return "", fmt.Errorf("compose is not available")
		}
		res, err := m.compose.Apply(ctx, pr, compose.ApplyInput{Project: a.Project, Environment: a.Environment, Node: m.nodeID(in.Node),
			Source: compose.Source{Compose: a.Compose, Variables: a.Env}})
		if err != nil {
			return "", err
		}
		var failed []string
		if in.Domains {
			for _, d := range a.Domains {
				if pod := composePod(res, d.Pod); pod != "" {
					failed = m.publishNoted(ctx, failed, d.Host, pod, d.Port, pr.UserID)
				}
			}
		}
		return fmt.Sprintf("compose stack %s/%s with %d pods", a.Project, a.Environment, len(res.Created)+len(res.Updated)) + notPublished(failed), nil
	case "image", "database":
		if err := m.ensureProject(a.Project, pr.UserID); err != nil {
			return "", err
		}
		s := *a.Spec
		s.Node = m.nodeID(in.Node)
		if _, exists := m.pods.Get(s.Name); exists {
			return "", api.Conflict("a pod named %s exists already", s.Name)
		}
		if err := m.ensureEnv(a.Project, a.Environment); err != nil {
			return "", err
		}
		if _, err := m.pods.Create(s, pr); err != nil {
			return "", err
		}
		var failed []string
		if in.Domains {
			for _, d := range a.Domains {
				failed = m.publishNoted(ctx, failed, d.Host, s.Name, d.Port, pr.UserID)
			}
		}
		return "pod " + s.Name + notPublished(failed), nil
	case "git":
		if m.Builds == nil {
			return "", fmt.Errorf("Git deploys are not available")
		}
		if a.Repo == nil || a.Repo.URL == "" {
			return "", fmt.Errorf("no repository address recorded")
		}
		if !pr.Can(pods.ActCreate, "*") {
			return "", api.ErrForbidden
		}
		rp := builds.Repo{ID: a.Name, URL: a.Repo.URL, Branch: a.Repo.Branch, Kind: a.Repo.Kind, Path: a.Repo.Path, Port: a.Repo.Port,
			Env: a.Env, Environment: a.Environment, Node: in.Node, AutoDeploy: true}
		if rp.Kind == "" {
			rp.Kind = builds.KindAuto
		}
		out, err := m.Builds.Connect(builds.Input{Repo: rp}, pr.UserID)
		if err != nil {
			return "", err
		}
		return "repository " + out.Repo.ID + " (building now)", nil
	}
	return "", fmt.Errorf("not imported: %s", strings.Join(a.Notes, "; "))
}

func (m *Module) ensureEnv(project, env string) error {
	p, ok := m.pods.GetProject(project)
	if !ok {
		return fmt.Errorf("no project %s", project)
	}
	for _, e := range p.Environments {
		if e == env {
			return nil
		}
	}
	p.Environments = append(p.Environments, env)
	return m.pods.PutProject(p)
}

func (m *Module) publish(ctx context.Context, host, pod string, port int, by string) error {
	if m.HTTPEndpoint == nil || host == "" || port == 0 {
		return nil
	}
	return m.HTTPEndpoint(ctx, host, pod, port, by)
}

func composePod(res *compose.ApplyResult, service string) string {
	pods := append(append([]string{}, res.Created...), res.Updated...)
	for _, p := range pods {
		if service == "" || p == service || strings.HasSuffix(p, "-"+service) {
			return p
		}
	}
	if len(pods) > 0 && service == "" {
		return pods[0]
	}
	return ""
}

// ---- helpers ----

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}

func anyList(v any) []any { l, _ := v.([]any); return l }

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func hostOf(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// gitURL turns git@github.com:o/r.git into a form Cloudify accepts as is.
func gitURL(s string) string {
	s = strings.TrimSpace(s)
	if s != "" && !strings.Contains(s, "://") && !strings.HasPrefix(s, "git@") {
		s = "https://github.com/" + strings.TrimPrefix(s, "/")
	}
	return s
}

func parseEnvBlock(s string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if ok {
			out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return out
}

// decodeMaybeB64 returns compose YAML that an API may send base64-encoded.
func decodeMaybeB64(s string) string {
	if s == "" || strings.Contains(s, "\n") || strings.Contains(s, ":") {
		return s
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		var v any
		if yaml.Unmarshal(b, &v) == nil {
			return string(b)
		}
	}
	return s
}

// publishNoted publishes a domain and adds it to failed (with why) if that
// fails, e.g. because the name already has DNS records in Cloudflare.
func (m *Module) publishNoted(ctx context.Context, failed []string, host, pod string, port int, by string) []string {
	if err := m.publish(ctx, host, pod, port, by); err != nil {
		return append(failed, host+" ("+err.Error()+")")
	}
	return failed
}

func notPublished(failed []string) string {
	if len(failed) == 0 {
		return ""
	}
	return "; not published: " + strings.Join(failed, ", ") + ". Add them with cloudify endpoints add"
}
