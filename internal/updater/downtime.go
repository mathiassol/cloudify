package updater

import (
	"fmt"

	"github.com/mathiassol/cloudify/internal/update"
)

// Downtime tells users exactly what an update will interrupt.
type Downtime struct {
	Rolling        bool   `json:"rolling"`        // servers update one at a time
	Servers        int    `json:"servers"`        // online servers in the plan
	ConsoleSeconds int    `json:"consoleSeconds"` // expected console/API interruption (0 = none)
	Console        string `json:"console"`
	PodsImpact     string `json:"podsImpact"` // none | vm-restart | restart
	Pods           string `json:"pods"`
	Connections    string `json:"connections,omitempty"` // raw TCP/UDP endpoint impact
	Summary        string `json:"summary"`
}

// restartSeconds is a measured daemon restart (stop, start, modules ready).
const restartSeconds = 3

// Estimate computes the downtime of moving the cluster to a release
// (m may be nil for a rollback to already-installed versions).
func (m *Module) Estimate(man *update.Manifest) Downtime {
	online := m.onlineNodes()
	d := Downtime{Servers: len(online), PodsImpact: update.PodsNone}
	extra := 0
	if man != nil {
		d.PodsImpact = man.Impact.Pods
		extra = man.Impact.ExtraDowntimeSeconds
	}
	if len(online) >= 2 {
		d.Rolling = true
		d.Console = fmt.Sprintf("No downtime: your %d servers update one at a time while the others keep serving the console and API.", len(online))
	} else {
		d.ConsoleSeconds = restartSeconds + extra
		d.Console = fmt.Sprintf("About %d seconds while Cloudify restarts on this server: the console and API pause, then reconnect by themselves.", d.ConsoleSeconds)
	}
	switch d.PodsImpact {
	case update.PodsVMRestart:
		d.Pods = "KVM virtual machine pods restart once (about 30-60 seconds each). Containers and sandboxes keep running."
	case update.PodsRestart:
		d.Pods = "Every pod restarts once (usually 5-30 seconds each, longer for big game servers)."
	default:
		d.Pods = "Pods keep running. Websites, game servers and VMs are not restarted."
	}
	if m.hasRawEndpoints() {
		d.Connections = "Websites stay up. Game/TCP/UDP endpoints keep running; players connected through another server's relay may need to reconnect once."
	}
	switch {
	case d.ConsoleSeconds == 0 && d.PodsImpact == update.PodsNone:
		d.Summary = "Zero downtime."
	case d.PodsImpact == update.PodsNone:
		d.Summary = fmt.Sprintf("Pods keep running; the console pauses for about %d seconds.", d.ConsoleSeconds)
	case d.ConsoleSeconds == 0:
		d.Summary = "Console stays up; some pods restart once."
	default:
		d.Summary = fmt.Sprintf("Console pauses about %d seconds; some pods restart once.", d.ConsoleSeconds)
	}
	return d
}

func (m *Module) hasRawEndpoints() bool {
	l, _ := m.c.Store.ListRaw("endpoints")
	for _, d := range l {
		if s := string(d.JSON); contains(s, `"kind":"tcp"`) || contains(s, `"kind":"udp"`) {
			return true
		}
	}
	return false
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
