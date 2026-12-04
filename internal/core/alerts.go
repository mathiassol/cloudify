package core

// Alert is something people may want to be told about (a crashed pod, an
// offline server, a failed backup). Modules raise alerts on the server that
// observed the problem; the notifications module delivers them to the
// configured channels. Raise each alert on exactly one server.
type Alert struct {
	Kind     string `json:"kind"`     // e.g. "pod.crashed" (see the notify catalog)
	Severity string `json:"severity"` // info | warning | critical
	Title    string `json:"title"`
	Message  string `json:"message,omitempty"`
	// Key identifies the condition for de-duplication and recovery, e.g.
	// "pod.crash:minecraft". A Resolved alert with the same key ends it.
	Key      string `json:"key,omitempty"`
	Resolved bool   `json:"resolved,omitempty"`
	Resource string `json:"resource,omitempty"` // e.g. "pod:minecraft"
	Link     string `json:"link,omitempty"`     // console path, e.g. "/pods/minecraft"
}

// Alert severities.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// RaiseAlert publishes an alert for delivery.
func (c *Core) RaiseAlert(a Alert) {
	if a.Severity == "" {
		a.Severity = SeverityWarning
	}
	c.Bus.Publish(Event{Type: "alert." + a.Kind, Resource: a.Resource, Data: a})
}
