package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
)

// A pod that moves to another server takes its metrics history along: the
// new server pulls the series from the old one before the pod starts there.

// PeerRoutes serves a pod's series to the server it is moving to.
func (m *Module) PeerRoutes(r chi.Router) {
	r.Get("/peer/metrics/pods/{pod}", func(w http.ResponseWriter, r *http.Request) {
		pod := chi.URLParam(r, "pod")
		if !api.ValidName(pod) {
			http.Error(w, "bad pod", http.StatusBadRequest)
			return
		}
		rows, err := m.db.Export("pod:" + pod + ":")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if rows == nil {
			rows = []Row{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rows)
	})
}

// PullPodHistory copies a pod's series from the server it moves from. An
// older server without the route leaves the history behind.
func (m *Module) PullPodHistory(ctx context.Context, pod, from string) error {
	if m.cluster == nil || from == "" || from == m.c.NodeID {
		return nil
	}
	resp, err := m.cluster.PeerDo(ctx, from, http.MethodGet, "/peer/metrics/pods/"+pod, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("metrics: peer returned %d", resp.StatusCode)
	}
	var rows []Row
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return err
	}
	prefix := "pod:" + pod + ":"
	keep := rows[:0]
	for _, r := range rows {
		if strings.HasPrefix(r.S, prefix) {
			keep = append(keep, r)
		}
	}
	m.received.Store(pod, time.Now())
	return m.db.Import(keep)
}
