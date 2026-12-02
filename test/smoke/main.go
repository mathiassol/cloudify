// Command smoke exercises a running cloudifyd over its API: it creates pods
// of each requested isolation level, waits for them to run, then checks
// exec, files, logs, stats and deletion.
//
//	go run ./test/smoke -url http://127.0.0.1:7080 -token "$(cat token)" -isolation container,sandbox
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

var (
	base  = flag.String("url", "http://127.0.0.1:7080", "cloudifyd URL")
	token = flag.String("token", "", "access token")
	isos  = flag.String("isolation", "container", "comma-separated isolation levels to test")
	image = flag.String("image", "docker.io/library/nginx:alpine", "container image")
	keep  = flag.Bool("keep", false, "keep pods after the test")
)

func call(method, path string, body any, out any) (int, error) {
	var rd io.Reader
	if b, ok := body.([]byte); ok {
		rd = bytes.NewReader(b)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, *base+"/api/v1"+path, rd)
	req.Header.Set("Authorization", "Bearer "+*token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil {
		if s, ok := out.(*string); ok {
			*s = string(b)
		} else if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s: %v: %s", path, err, b)
		}
	}
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp.StatusCode, nil
}

func must(err error) {
	if err != nil {
		fmt.Println("FAIL:", err)
		os.Exit(1)
	}
}

type pod struct {
	Pod struct {
		Name   string `json:"name"`
		Status struct {
			Phase   string `json:"phase"`
			Message string `json:"message"`
			IP      string `json:"ip"`
		} `json:"status"`
	} `json:"pod"`
}

func waitRunning(name string, timeout time.Duration) pod {
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		var p pod
		must2(call("GET", "/pods/"+name, nil, &p))
		s := p.Pod.Status.Phase + " " + p.Pod.Status.Message
		if s != last {
			fmt.Printf("  %s: %s\n", name, s)
			last = s
		}
		if p.Pod.Status.Phase == "running" {
			return p
		}
		time.Sleep(time.Second)
	}
	must(fmt.Errorf("%s did not reach running within %s (last: %s)", name, timeout, last))
	return pod{}
}

func must2(_ int, err error) { must(err) }

func main() {
	flag.Parse()
	var rts map[string]any
	must2(call("GET", "/runtimes", nil, &rts))
	fmt.Printf("runtimes: %v\n", rts["runtimes"])
	for _, iso := range strings.Split(*isos, ",") {
		name := "smoke-" + iso
		fmt.Printf("== %s\n", iso)
		_, _ = call("DELETE", "/pods/"+name, nil, nil)
		time.Sleep(2 * time.Second)
		spec := map[string]any{"name": name, "isolation": iso, "image": *image, "volumes": []map[string]string{{"name": "data", "path": "/data"}},
			"ports": []map[string]any{{"port": 80}}, "memoryMB": 256}
		timeout := 5 * time.Minute
		if iso == "vm" {
			spec = map[string]any{"name": name, "isolation": "vm", "image": "ubuntu-24.04", "memoryMB": 1024, "cpu": 1, "diskGB": 8}
			timeout = 15 * time.Minute
		}
		must2(call("POST", "/pods", spec, nil))
		p := waitRunning(name, timeout)
		fmt.Println("  ip:", p.Pod.Status.IP)

		// exec (VMs need a moment for sshd after boot)
		var res struct {
			ExitCode int    `json:"exitCode"`
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
		}
		var err error
		for i := 0; i < 90; i++ {
			if _, err = call("POST", "/pods/"+name+"/exec", map[string]any{"shell": "echo hello-from-$(hostname) && uname -r"}, &res); err == nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
		must(err)
		if !strings.Contains(res.Stdout, "hello-from-"+name) {
			must(fmt.Errorf("exec output %q", res.Stdout))
		}
		fmt.Printf("  exec ok: %s", res.Stdout)

		// files
		target := "/data/smoke.txt"
		if iso == "vm" {
			target = "/root/smoke.txt"
		}
		must2(call("PUT", "/pods/"+name+"/files/content?path="+target, []byte("cloudify-smoke"), nil))
		var content string
		must2(call("GET", "/pods/"+name+"/files/content?path="+target, nil, &content))
		if content != "cloudify-smoke" {
			must(fmt.Errorf("file roundtrip got %q", content))
		}
		must2(call("POST", "/pods/"+name+"/exec", map[string]any{"cmd": []string{"cat", target}}, &res))
		if res.Stdout != "cloudify-smoke" {
			must(fmt.Errorf("file not visible inside pod: %q", res.Stdout))
		}
		var listing map[string]any
		must2(call("GET", "/pods/"+name+"/files?path=/", nil, &listing))
		fmt.Printf("  files ok (%d entries at /, volumesOnly=%v)\n", len(listing["entries"].([]any)), listing["volumesOnly"])

		// network egress
		if iso != "vm" {
			_, err = call("POST", "/pods/"+name+"/exec", map[string]any{"shell": "wget -q -O /dev/null -T 10 http://1.1.1.1 && echo egress-ok", "timeoutSeconds": 20}, &res)
			fmt.Printf("  egress: %s%s\n", strings.TrimSpace(res.Stdout), strings.TrimSpace(res.Stderr))
		}

		var logs string
		must2(call("GET", "/pods/"+name+"/logs?tail=5", nil, &logs))
		fmt.Printf("  logs ok (%d bytes)\n", len(logs))
		var stats map[string]any
		must2(call("GET", "/pods/"+name+"/stats", nil, &stats))
		fmt.Printf("  stats: %v\n", stats["stats"])

		// stop/start keeps volume data
		if iso != "vm" {
			must2(call("POST", "/pods/"+name+"/stop", nil, nil))
			for i := 0; i < 60; i++ {
				var p pod
				must2(call("GET", "/pods/"+name, nil, &p))
				if p.Pod.Status.Phase == "stopped" {
					break
				}
				time.Sleep(time.Second)
			}
			must2(call("GET", "/pods/"+name+"/files/content?path=/data/smoke.txt", nil, &content))
			if content != "cloudify-smoke" {
				must(fmt.Errorf("volume file not readable while stopped: %q", content))
			}
			fmt.Println("  stopped; volume readable while stopped")
			must2(call("POST", "/pods/"+name+"/start", nil, nil))
			waitRunning(name, time.Minute)
		}
		if !*keep {
			must2(call("DELETE", "/pods/"+name, nil, nil))
		}
		fmt.Printf("PASS %s\n", iso)
	}
}
